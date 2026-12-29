package site

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/moby/patternmatcher"
	"github.com/moby/patternmatcher/ignorefile"
	"go.yaml.in/yaml/v3"
)

var place = machine.Place
var sensitive = regexp.MustCompile(`(?i)^(\.env($|[.-])|.*\.(env|pem|key|p12|pfx|jks|keystore)$|id_(rsa|ed25519|ecdsa|dsa)|\.npmrc|\.netrc|credentials.*|.*service.account.*json|.*private.key.*|secrets?\.)`)

type source struct {
	dir   string
	files []string
	v     Version
}

func scan(ctx context.Context, dir string, include []string) (source, error) {
	return scanTree(ctx, dir, include, false)
}
func scanTree(ctx context.Context, dir string, include []string, repo bool) (source, error) {
	src := source{dir: dir}
	git := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		return cmd.Output()
	}
	if !repo {
		if hash, e := git("rev-parse", "HEAD"); e == nil {
			src.v.Commit = strings.TrimSpace(string(hash))
			b, _ := git("status", "--porcelain", "--", ".")
			src.v.Dirty = len(b) > 0
		}
	}
	var matchers []*patternmatcher.PatternMatcher
	for _, file := range []string{".dockerignore", ".gitignore"} {
		b, err := os.ReadFile(filepath.Join(dir, file))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return src, err
		}
		patterns, err := ignorefile.ReadAll(bytes.NewReader(b))
		if err != nil {
			return src, err
		}
		if file == ".gitignore" {
			for i, p := range patterns {
				if !strings.Contains(p, "/") {
					neg := ""
					if strings.HasPrefix(p, "!") {
						neg = "!"
						p = p[1:]
					}
					patterns[i] = neg + "**/" + p
				}
			}
		}
		m, err := patternmatcher.New(patterns)
		if err != nil {
			return src, err
		}
		matchers = append(matchers, m)
	}
	var paths []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		if d.IsDir() {
			if slices.Contains([]string{".git", "node_modules", ".ssh", ".aws", ".gnupg", ".kube", ".docker"}, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		if repo && hidden(rel) {
			return nil
		}
		if repo || !slices.Contains(include, rel) {
			for _, part := range strings.Split(rel, "/") {
				if sensitive.MatchString(part) {
					return nil
				}
			}
		}
		if !slices.Contains(include, rel) {
			for _, m := range matchers {
				skip, e := m.MatchesOrParentMatches(rel)
				if skip || e != nil {
					return e
				}
			}
		}
		paths = append(paths, rel)
		return nil
	})
	if err != nil {
		return src, err
	}
	// Git knows the ignore rules of parent and nested folders.
	ignored := map[string]bool{}
	if len(paths) > 0 {
		cmd := repoGit(ctx, dir, "check-ignore", "--no-index", "-z", "--stdin")
		cmd.Stdin = strings.NewReader(strings.Join(paths, "\x00") + "\x00")
		b, err := cmd.Output()
		if repo && err != nil && (cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1) {
			return src, errors.New("cannot check Git ignore rules")
		}
		for _, p := range bytes.Split(b, []byte{0}) {
			ignored[string(p)] = true
		}
	}
	for _, p := range paths {
		if ignored[p] && !slices.Contains(include, p) {
			continue
		}
		info, e := os.Stat(filepath.Join(dir, p))
		if e != nil {
			return src, e
		}
		src.files = append(src.files, p)
		src.v.Size += info.Size()
	}
	return src, nil
}

func archive(write func(*tar.Writer) error) io.ReadCloser {
	r, w := io.Pipe()
	go func() {
		t := tar.NewWriter(w)
		err := write(t)
		if err == nil {
			err = t.Close()
		}
		w.CloseWithError(err)
	}()
	return r
}
func add(t *tar.Writer, root, file, name string, portable ...bool) error {
	f, err := os.OpenInRoot(root, file)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	h, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return err
	}
	h.Name = name
	if len(portable) > 0 && portable[0] {
		h.ModTime = time.Time{}
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "", ""
	}
	h.Format = tar.FormatPAX
	h.AccessTime = time.Time{}
	h.ChangeTime = time.Time{}
	if err = t.WriteHeader(h); err != nil || info.IsDir() {
		return err
	}
	_, err = io.Copy(t, f)
	return err
}
func (src source) stream() io.ReadCloser {
	return archive(func(t *tar.Writer) error {
		for _, p := range src.files {
			if err := add(t, src.dir, p, p); err != nil {
				return err
			}
		}
		return nil
	})
}

// Each destination is a fresh directory. Never follow links from an archive.
func extract(r io.Reader, dir string, data bool) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if !data { // an image keeps these rights, and its user may be another one
		if err := os.Chmod(dir, 0755); err != nil {
			return err
		}
	}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			_, err = io.Copy(io.Discard, r)
			return err
		}
		if err != nil {
			return err
		}
		if !filepath.IsLocal(h.Name) || filepath.Clean(h.Name) != h.Name {
			return errors.New("invalid path in upload")
		}
		path := filepath.Join(dir, h.Name)
		if h.Typeflag == tar.TypeDir {
			if err = openFolder(path); err != nil {
				return err
			}
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return errors.New("only ordinary files and folders can be sent")
		}
		if err = openFolder(filepath.Dir(path)); err != nil {
			return err
		}
		mode := os.FileMode(h.Mode) & 0777
		if !data {
			mode = 0600 | mode&0555
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, tr)
		err = errors.Join(err, f.Chmod(mode), f.Close())
		if err != nil {
			return err
		}
		if err = os.Chtimes(path, h.ModTime, h.ModTime); err != nil {
			return err
		}
	}
}

func detect(ctx context.Context, n *node.Node, s *Site, src source) ([]string, error) {
	exists := func(file string) bool { return slices.Contains(src.files, file) }
	if s.Compose == "" && s.Docker == "" {
		for _, file := range []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"} {
			if exists(file) {
				s.Compose = file
				break
			}
		}
	}
	if s.Compose != "" {
		if !exists(s.Compose) {
			return nil, errors.New("the Compose file is missing or ignored")
		}
		s.Kind = "stack"
		b, err := os.ReadFile(filepath.Join(src.dir, s.Compose))
		if err != nil {
			return nil, err
		}
		if bytes.Contains(b, []byte("extends:")) {
			if _, e := exec.LookPath("docker"); e == nil {
				doc, e := resolve(ctx, n, *s, src.dir)
				if e != nil {
					return nil, e
				}
				b, e = yaml.Marshal(doc)
				if e != nil {
					return nil, e
				}
			}
		}
		var cfg struct {
			Services map[string]struct{ Ports, Expose, Volumes []any }
		}
		if yaml.Unmarshal(b, &cfg) != nil {
			return nil, errors.New("cannot read the services in " + s.Compose)
		}
		var binds []Folder
		for _, app := range cfg.Services {
			for _, v := range app.Volumes {
				var folder Folder
				if long, ok := v.(object); ok {
					folder.Host, _ = long["source"].(string)
					folder.Inside, _ = long["target"].(string)
					folder.Read = long["read_only"] == true
				} else {
					p := strings.Split(fmt.Sprint(v), ":")
					if len(p) > 1 {
						folder = Folder{p[0], p[1], len(p) > 2 && p[2] == "ro"}
					}
				}
				if filepath.IsAbs(folder.Host) {
					binds = append(binds, folder)
				}
			}
		}
		if _, _, err := s.bindPaths(binds); err != nil {
			return nil, err
		}
		if s.Service == "" {
			if _, ok := cfg.Services["web"]; ok {
				s.Service = "web"
			} else {
				for k, v := range cfg.Services {
					if len(v.Ports) > 0 || len(cfg.Services) == 1 {
						if s.Service != "" {
							return nil, errors.New("several services have ports. Choose --service")
						}
						s.Service = k
					}
				}
			}
		}
		app, ok := cfg.Services[s.Service]
		if !ok {
			return nil, errors.New("choose a web service with --service")
		}
		ports := app.Ports
		if len(ports) == 0 {
			ports = app.Expose
		}
		if s.Inner == 0 && len(ports) == 1 {
			p := ports[0]
			if obj, ok := p.(map[string]any); ok {
				p = obj["target"]
			}
			bits := strings.Split(fmt.Sprint(p), ":")
			s.Inner, _ = strconv.Atoi(strings.TrimSuffix(bits[len(bits)-1], "/tcp"))
		}
		if s.Inner == 0 {
			return nil, errors.New("choose the container port with --port")
		}
		return []string{fmt.Sprintf("%s serves %s on %d", s.Compose, s.Service, s.Inner)}, nil
	}
	if s.Docker != "" || exists("Dockerfile") {
		if s.Docker == "" {
			s.Docker = "Dockerfile"
		}
		if !exists(s.Docker) {
			return nil, errors.New("the Dockerfile is missing or ignored")
		}
		s.Kind = "container"
		s.Service = "web"
		if s.Inner == 0 {
			b, _ := os.ReadFile(filepath.Join(src.dir, s.Docker))
			m := regexp.MustCompile(`(?im)^\s*EXPOSE\s+([0-9]+)`).FindSubmatch(b)
			if m != nil {
				s.Inner, _ = strconv.Atoi(string(m[1]))
			} else {
				s.Inner = 8080
			}
		}
		return []string{fmt.Sprintf("build %s and serve port %d", s.Docker, s.Inner)}, nil
	}
	if !exists("index.html") {
		return nil, errors.New("choose a folder with index.html, a Dockerfile or a Compose file")
	}
	s.Kind = "static"
	return []string{"serve index.html and the other files directly"}, nil
}

func describe(f settings.Files, s Site) Plan {
	p := Plan{Site: s, Address: Address(f, s), Machine: s.On, Who: "devices on the tailnet"}
	p.Route = []Hop{{"address", p.Address, ""}}
	if s.Public {
		p.Who = "anyone on the internet"
		p.Route = append(p.Route, Hop{"gateway", f.Network().Gateway, f.Network().Route})
		p.Warnings = append(p.Warnings, "This site is public and stays public until you make it private or it stops.")
	}
	if s.Password != "" {
		p.Who += " with the site password"
	}
	p.Route = append(p.Route, Hop{"machine", s.On, origin(f, s.On, s.Port)})
	target := s.To
	switch s.Kind {
	case "static":
		target = "static files"
	case "stack", "container":
		target = fmt.Sprintf("%s:%d", s.Service, s.Inner)
		p.Route = append(p.Route, Hop{"container", s.Service, target})
		p.Warnings = append(p.Warnings, "Writable relative mounts, named volumes and image volumes use sites/"+s.Name+"/data on the host.")
		p.Files = append(p.Files, Generated{"compose.json", fmt.Sprintf("loopback to %s, memory and process limits", target)})
	}
	p.Files = append(p.Files, Generated{"live.json", fmt.Sprintf("port %d to %s", s.Port, target)})
	if s.Kind == "stack" {
		p.Warnings = append(p.Warnings, "LYNK replaces container names, published ports, restart policies and env files. It uses site env and applies no-new-privileges.")
	}
	if len(s.Data) > 0 {
		p.Warnings = append(p.Warnings, "Services sharing data stop briefly during the switch.")
	}
	return p
}
func showPlan(c *cli.Ctx, p Plan) {
	c.Set("plan", p)
	if p.Keys != nil {
		showKeys(c, p.Keys)
	}
	c.Say("%s  %s  %s", p.Address, p.Who, p.Site.Kind)
	if !p.Site.Until.IsZero() {
		c.Say("Stops %s", p.Site.Until.Format(time.RFC3339))
	}
	for _, v := range p.Site.Data {
		c.Say("Data  %s to %s", v.Host, v.Inside)
	}
	c.Say("%s  %s  %d bytes", p.Machine, p.Why, p.Upload)
	for _, v := range p.Found {
		c.Say("%s", v)
	}
	for _, v := range p.Route {
		c.Say("%s  %s  %s", v.What, v.Name, v.Text)
	}
	for _, v := range p.Files {
		c.Say("%s  %s", v.Name, v.Text)
	}
	for _, v := range p.Warnings {
		c.Say("%s", v)
	}
}
func plan(c *cli.Ctx, f settings.Files, s Site, tree string) (Plan, source, error) {
	var src source
	var found []string
	var err error
	path := expandHome(c.Node.Home, c.Text("source"))
	if path == "" {
		path = s.SourceFolder
	}
	if s.Repo == "" {
		s.SourceMachine = c.Node.Name
		s.Project, s.Dir = "", ""
	}
	on := c.Text("--on")
	if s.On != "" {
		if on != "" && on != s.On {
			return Plan{}, src, cli.Fix("site_location", "move the site to change machines", "lynk site move "+s.Name+" "+on, true)
		}
		on = s.On
	}
	if port, e := strconv.Atoi(path); e == nil {
		if on == "" {
			on = c.Node.Name
		}
		s.SourceFolder = path
		s.Kind = "proxy"
		s.To = local(port)
		found = []string{"use the program listening on " + s.To}
	} else {
		if s.Repo != "" {
			path = filepath.Join(tree, s.Dir)
		} else {
			if !filepath.IsAbs(path) {
				path = filepath.Join(c.Dir, path)
			}
			s.SourceFolder = filepath.Clean(path)
			if p, ok := project.Of(c, c.Node, path); ok {
				if root, e := project.Folder(c.Node, p.Name); e == nil {
					s.Project = p.Name
					s.Dir, _ = filepath.Rel(root, path)
				}
			} else {
				s.Dir, _ = c.Node.FromHome(path)
			}
		}
		src, err = scanTree(c, path, s.Include, s.Repo != "")
		if err != nil {
			return Plan{}, src, err
		}
		if on != "" {
			s.On = on
			if err = expandFolders(c, &s); err != nil {
				return Plan{}, src, err
			}
		}
		found, err = detect(c, c.Node, &s, src)
		if s.Kind == "static" && s.Repo == "" {
			src.files = slices.DeleteFunc(src.files, func(p string) bool {
				if hidden(p) {
					if fi, e := os.Stat(filepath.Join(src.dir, p)); e == nil {
						src.v.Size -= fi.Size()
					}
					return true
				}
				return false
			})
		}
		if err != nil {
			return Plan{}, src, err
		}
	}
	choice, err := place(c, c.Node, machine.Need{Only: on, Group: "sites", Disk: src.v.Size * 2})
	if err != nil {
		return Plan{}, src, err
	}
	s.On = choice.Machine
	if err = expandFolders(c, &s); err != nil {
		return Plan{}, src, err
	}
	s.By = c.By
	if s.Port == 0 {
		s.Port = freePort(f, s.On)
	}
	if err = validate(f, s); err != nil {
		return Plan{}, src, err
	}
	if s.Kind == "proxy" && s.On == c.Node.Name {
		if _, err = check(c, s, deployment{Target: "http://" + s.To, Version: s.Version}); err != nil {
			return Plan{}, src, err
		}
	}
	src.v.At = time.Now()
	src.v.By = c.By
	src.v.Note = c.Text("--note")
	p := describe(f, s)
	if s.Repo == "" && s.Kind != "proxy" {
		found = append([]string{"Folder " + s.SourceFolder + " on " + s.SourceMachine}, found...)
	}
	p.Found = found
	p.Upload = src.v.Size
	p.Why = choice.Why
	preview(c, f, &p, src)
	return p, src, nil
}

func hidden(p string) bool {
	for _, part := range strings.Split(p, "/") {
		if strings.HasPrefix(part, ".") && part != ".well-known" || strings.Contains(strings.ToLower(part), ".tfstate") {
			return true
		}
	}
	return false
}
