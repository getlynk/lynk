package artifact

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"golang.org/x/net/html"
)

var hidden = regexp.MustCompile(`(?i)(^|/)(\.[^/]+|[^/]+\.env|id_(rsa|ed25519|ecdsa)|credentials\.json)(/|$)`)
var skip = regexp.MustCompile(`(?i)(^|/)(\.git|node_modules|__pycache__|\.DS_Store|\._[^/]*)(/|$)`)
var secret = regexp.MustCompile(
	`(?:-----BEGIN [A-Z ]*PRIVATE KEY-----)|(?:\bAKIA[0-9A-Z]{16}\b)|(?:\b(gh[pousr]_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{60,}))|(?:\bsk-(ant-|proj-|live-)?[A-Za-z0-9_-]{32,})|(?:\b[rs]k_live_[0-9A-Za-z]{16,})|(?:\bwhsec_[0-9A-Za-z+/]{24,})|(?:\btskey-[a-z]+-[0-9A-Za-z-]{16,})|(?:\bnpm_[0-9A-Za-z]{36}\b)|(?:\bglpat-[0-9A-Za-z_-]{20,})|(?:\bGOCSPX-[0-9A-Za-z_-]{20,})|(?:\bAGE-SECRET-KEY-1[0-9A-Z]{50,})|(?:\beyJ[0-9A-Za-z_-]{10,}\.eyJ[0-9A-Za-z_-]{10,}\.[0-9A-Za-z_-]{20,})|(?:(?i)\bauthorization:\s*bearer\s+[0-9a-z._~+/-]{24,})|(?:\b(postgres(ql)?|mysql|mongodb(\+srv)?|rediss?|amqps?|https?)://[^\s:/@'\"<>]+:[^\s:/@'\"<>$\{]{6,}@)|(?:\bxox[abprs]-[A-Za-z0-9-]{20,})|(?:\bAIza[0-9A-Za-z_-]{35}\b)|(?:\bart_[A-Za-z0-9_-]{43}\b)|\blynk_[a-zA-Z0-9_-]{43}\b`)

func digest(path string, check bool) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return "", errors.New("expected a regular file")
	}
	h := sha256.New()
	buf := make([]byte, 256<<10)
	start := 0
	for {
		n, err := f.Read(buf[start:])
		end := start + n
		h.Write(buf[start:end])
		if check && secret.Match(buf[:end]) {
			return "", errors.New("possible secret. Remove it or use --allow-secrets for a false alarm")
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		start = min(end, 1024)
		copy(buf, buf[end-start:end])
	}
	return fmt.Sprintf("sha256:%x", h.Sum(nil)), nil
}
func expand(c *cli.Ctx, p string) string {
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(c.Node.Home, p[2:])
	}
	return p
}

var markdownImage = regexp.MustCompile(`!\[[^\]\n]*\]\(\s*<?([^)\s>]+)`)
var cssURL = regexp.MustCompile(`url\(\s*['"]?([^'")]+)`)
var heading = regexp.MustCompile(`(?m)^#\s+(.+)$`)

func references(name, path string) (title string, refs []string) {
	ext := strings.ToLower(filepath.Ext(name))
	if !slices.Contains([]string{".md", ".markdown", ".html", ".htm", ".css"}, ext) {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 20<<20))
	if err != nil {
		return
	}
	switch ext {
	case ".html", ".htm":
		z := html.NewTokenizer(bytes.NewReader(data))
		for {
			t := z.Next()
			if t == html.ErrorToken {
				break
			}
			if t != html.StartTagToken && t != html.SelfClosingTagToken {
				continue
			}
			tag := z.Token()
			if tag.Data == "title" && title == "" && z.Next() == html.TextToken {
				title = string(z.Text())
			}
			for _, a := range tag.Attr {
				if a.Key == "src" || a.Key == "poster" || a.Key == "href" && tag.Data == "link" {
					refs = append(refs, a.Val)
				}
				if a.Key == "srcset" {
					for _, p := range strings.Split(a.Val, ",") {
						if v := strings.Fields(p); len(v) > 0 {
							refs = append(refs, v[0])
						}
					}
				}
			}
		}
	case ".md", ".markdown":
		if m := heading.FindSubmatch(data); m != nil {
			title = string(m[1])
		}
		for _, m := range markdownImage.FindAllSubmatch(data, -1) {
			refs = append(refs, string(m[1]))
		}
	case ".css":
		for _, m := range cssURL.FindAllSubmatch(data, -1) {
			refs = append(refs, string(m[1]))
		}
	}
	return
}
func gather(c *cli.Ctx, root string, pipe bool) (map[string]string, string, error) {
	files := map[string]string{}
	if !pipe {
		abs, err := filepath.Abs(root)
		if err != nil {
			return nil, "", err
		}
		real, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return nil, "", err
		}
		for _, p := range []string{abs, real} {
			if rel, ok := c.Node.FromHome(p); ok {
				p = rel
			}
			if !c.Has("--hidden") && hidden.MatchString(filepath.ToSlash(p)) {
				return nil, "", errors.New("use --hidden to publish a hidden path")
			}
		}
		root = real
	}
	st, err := os.Stat(root)
	if err != nil {
		return nil, "", err
	}
	if !st.IsDir() {
		if !st.Mode().IsRegular() {
			return nil, "", errors.New("publish a file or folder")
		}
		name := c.Text("--as")
		if name == "" {
			name = filepath.Base(root)
		}

		files[name] = root
		if !pipe {
			dir := filepath.Dir(root)
			todo := []string{name}
			for len(todo) > 0 {
				here := todo[0]
				todo = todo[1:]
				_, refs := references(here, files[here])
				for _, r := range refs {
					u, e := url.Parse(r)
					if e != nil || u.IsAbs() || u.Host != "" || !filepath.IsLocal(u.Path) && !strings.HasPrefix(u.Path, "../") {
						continue
					}
					p := filepath.Join(filepath.Dir(here), u.Path)
					if !filepath.IsLocal(p) || skip.MatchString(p) || hidden.MatchString(p) || files[p] != "" {
						continue
					}
					real := filepath.Join(dir, p)
					resolved, e := filepath.EvalSymlinks(real)
					if e != nil || real != resolved {
						continue
					}
					if info, e := os.Stat(real); e == nil && info.Mode().IsRegular() {
						files[p] = real
						todo = append(todo, p)
						if len(files) > 5000 {
							return nil, "", errors.New("at most 5000 files")
						}
					}
				}
			}
		}
		return files, name, nil
	}
	if rel, e := filepath.Rel(root, c.Node.Home); e == nil && filepath.IsLocal(rel) {
		return nil, "", errors.New("cannot publish a whole home folder")
	}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if path == root {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		if skip.MatchString(rel) || !c.Has("--hidden") && hidden.MatchString(rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			if !utf8.ValidString(rel) {
				return errors.New("file name must be UTF-8")
			}
			files[rel] = path
		}
		if len(files) > 5000 {
			return errors.New("at most 5000 files")
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	for _, n := range []string{"index.html", "index.md", "README.md"} {
		if files[n] != "" {
			return files, n, nil
		}
	}
	if len(files) == 1 {
		for n := range files {
			return files, n, nil
		}
	}
	if len(files) == 0 {
		return nil, "", errors.New("the folder is empty")
	}
	return files, "", nil
}
func source(c *cli.Ctx, value string) (store.Source, error) {
	p := expand(c, value)
	if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
		p, err = filepath.Abs(p)
		if err != nil {
			return store.Source{}, err
		}
		sum, err := digest(p, false)
		return store.Source{Kind: "file", Ref: c.Node.Name + ":" + p, Name: filepath.Base(p), State: sum}, err
	}
	hub, _ := c.Node.Settings().Machine(c.Node.Settings().Network().Hub)
	if u, err := url.Parse(value); err == nil && (u.Scheme == "http" || u.Scheme == "https") && (u.Hostname() != hub.Host || !strings.HasPrefix(u.Path, "/a/")) {
		u.User = nil
		value = u.String()
		if secret.MatchString(value) {
			return store.Source{}, errors.New("remove the key from the source address")
		}
		return store.Source{Kind: "web", Ref: value, Name: value[:min(len(value), 200)], State: time.Now().UTC().Format(time.RFC3339)}, nil
	}
	id, n, err := parse(value)
	s := store.Source{Kind: "artifact", Ref: id}
	if n > 0 {
		s.State = strconv.Itoa(n)
	}
	return s, err
}

type metadataKey struct{}

func provenance(c *cli.Ctx, path string) json.RawMessage {
	tool := os.Getenv("AI_AGENT")
	if os.Getenv("CLAUDECODE") != "" {
		tool = "claude-code"
	} else if os.Getenv("CODEX_THREAD_ID") != "" {
		tool = "codex"
	}
	m := map[string]string{"machine": c.Node.Name, "thread": os.Getenv("T3CODE_THREAD_ID"), "model": os.Getenv("CODEX_MODEL"), "tool": tool, "path": path}
	if client, ok := c.Value(metadataKey{}).(map[string]string); ok {
		maps.Copy(m, client)
	}
	dir := path
	if st, e := os.Stat(dir); e == nil && !st.IsDir() {
		dir = filepath.Dir(path)
	}
	git := func(args ...string) string {
		cmd := exec.CommandContext(c, "git", args...)
		cmd.Dir = dir
		b, _ := cmd.Output()
		return strings.TrimSpace(string(b))
	}
	if top := git("rev-parse", "--show-toplevel"); top != "" {
		m["path"], _ = filepath.Rel(top, path)
		m["branch"] = git("branch", "--show-current")
		m["commit"] = git("rev-parse", "--short=12", "HEAD")
		if u, e := url.Parse(git("remote", "get-url", "origin")); e == nil {
			u.User = nil
			u.RawQuery = ""
			m["repository"] = strings.TrimSuffix(u.String(), ".git")
		}
	}
	for k, v := range m {
		if v == "" || secret.MatchString(v) {
			delete(m, k)
		}
	}
	b, _ := json.Marshal(m)
	return b
}
func publish(c *cli.Ctx, x client, expires string) error {
	path := expand(c, c.Text("path"))
	pipe := path == "-"
	if pipe {
		if !c.Has("--as") {
			return errors.New("name the pipe with --as NAME")
		}
		f, err := os.CreateTemp("", "lynk-pipe-*")
		if err != nil {
			return err
		}
		path = f.Name()
		defer os.Remove(path)
		n, err := io.Copy(f, io.LimitReader(c.In, 5<<30+1))
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
		if n > 5<<30 {
			return errors.New("file exceeds 5 GB")
		}
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	files, entry, err := gather(c, path, pipe)
	if err != nil {
		return err
	}
	if c.Has("--entry") {
		entry = c.Text("--entry")
		if files[entry] == "" {
			return errors.New("the entry is missing")
		}
	}
	d := store.Draft{Expires: expires, Keep: c.Has("--keep"), Title: c.Text("--title"), Entry: entry, Note: c.Text("--note"), Answers: c.Text("--answers"), Request: store.NewID()}
	if pipe {
		path = c.Dir
	}
	d.MadeWith = provenance(c, path)
	warnings := []string{}
	var before store.Version
	route := "artifacts"
	if c.Has("--to") {
		id, n, e := parse(c.Text("--to"))
		if e != nil {
			return e
		}
		route += "/" + id + "/versions"
		d.Base = n
		_, before, e = x.item(id, 0)
		if e != nil {
			return e
		}
		if len(before.Sources) > 0 && !c.Has("--from") {
			warnings = append(warnings, "The previous version named sources. Repeat --from to keep watching them.")
		}
	} else if d.Title == "" {
		d.Title, _ = references(entry, files[entry])
		if d.Title == "" {
			d.Title = filepath.Base(path)
			if c.Has("--as") {
				d.Title = c.Text("--as")
			}
		}
	}
	if len(d.Title) > 300 {
		d.Title = strings.ToValidUTF8(d.Title[:300], "")
	}
	if c.Has("--recipe") {
		r := c.Text("--recipe")
		if strings.HasPrefix(r, "@") && c.Value(metadataKey{}) == nil {
			b, e := os.ReadFile(expand(c, r[1:]))
			if e != nil {
				return e
			}
			r = string(b)
		}
		d.Recipe = &r
	}
	check := !c.Has("--allow-secrets")
	if check && (secret.MatchString(d.Title) || secret.MatchString(d.Note) || d.Recipe != nil && secret.MatchString(*d.Recipe)) {
		return errors.New("possible secret in title, note or recipe")
	}
	for _, v := range c.All("--from") {
		s, e := source(c, v)
		if e != nil {
			return e
		}
		d.Sources = append(d.Sources, s)
	}
	paths := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		sum, e := digest(files[name], check)
		if e != nil {
			return fmt.Errorf("%s: %w", name, e)
		}
		paths[sum] = files[name]
		d.Files = append(d.Files, store.File{Path: name, Digest: sum})
	}
	var out struct {
		store.Item
		Unchanged bool `json:"unchanged"`
	}
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-c.Done():
				return c.Err()
			case <-time.After(time.Second << (attempt - 1)):
			}
		}
		var need struct{ Lacking []string }
		err = x.call("POST", "objects/lacking", fields{"digests": slices.Sorted(maps.Keys(paths))}, &need)
		if err == nil {
			for _, sum := range need.Lacking {
				f, e := os.Open(paths[sum])
				if e != nil {
					return e
				}
				resp, e := x.Peer(c, x.Settings().Network().Hub, "PUT", "/artifact/api/objects/"+sum, nil, f)
				f.Close()
				if e != nil {
					err = e
					break
				}
				resp.Body.Close()
			}
		}
		if err == nil {
			err = x.call("POST", route, d, &out)
		}
		// Making room for a new file can remove a trashed file we expected to reuse.
		var missing store.Missing
		if err == nil || !errors.As(err, &missing) && !errors.Is(err, node.ErrAway) && !errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
	}
	if err != nil {
		return err
	}
	v, err := out.Get(0)
	if err != nil {
		return err
	}
	out.Versions = nil
	result(c, out)
	c.Set("version_link", v.Link)
	c.Set("note", v.Note)
	c.Set("can_be_made_again", v.Recipe != "")
	names := []string{}
	for _, s := range v.Sources {
		names = append(names, s.Name)
	}
	c.Set("made_from", names)
	if v.Changes != nil && !out.Unchanged {
		c.Set("changes", v.Changes)
	}
	expiry := "never expires"
	if out.Expires != "" {
		expiry = "expires " + out.Expires[:10]
	}
	c.Set("expiry", expiry)
	c.Say("%s\n%s\nversion %d of %s, %d files", out.Link, expiry, out.Latest, out.Title, out.Files)
	if v.Recipe == "" {
		warnings = append(warnings, "Use --recipe to say how to make this again.")
	}
	if !out.Unchanged && before.Number != 0 && d.Base == 0 {
		var old, now map[string]string
		json.Unmarshal(before.MadeWith, &old)
		json.Unmarshal(d.MadeWith, &now)
		if old["machine"] != now["machine"] || old["thread"] != now["thread"] {
			warnings = append(warnings, fmt.Sprintf("Version %d was by %s. Check lynk artifact diff %s. Use --to LINK/v/N to catch changes before publishing.", before.Number, before.By, out.ID))
		}
	}
	for _, w := range warnings {
		c.Note("%s", w)
	}
	c.Set("warnings", warnings)
	return nil
}
