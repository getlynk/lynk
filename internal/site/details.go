package site

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

func expandHome(home, path string) string {
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(home, path[2:])
	}
	return path
}
func expandFolders(c *cli.Ctx, s *Site) error {
	homes := map[string]string{c.Node.Name: c.Node.Home}
	expand := func(on string, p *string) error {
		if !strings.HasPrefix(*p, "~/") {
			return nil
		}
		if homes[on] == "" {
			ans, e := send(c, c.Node, on, request{Name: s.Name, Action: "home"}, nil)
			if e != nil {
				return e
			}
			homes[on] = ans.Text
		}
		*p = expandHome(homes[on], *p)
		return nil
	}
	for i := range s.Data {
		if e := expand(s.On, &s.Data[i].Host); e != nil {
			return e
		}
	}
	for i := range s.WaitFor {
		if e := expand(s.On, &s.WaitFor[i]); e != nil {
			return e
		}
	}
	if s.Backup != nil {
		return expand(s.Backup.To, &s.Backup.Dir)
	}
	return nil
}
func (m *manager) republish(ctx context.Context, q request) (response, error) {
	f, e := m.Newest(ctx)
	if e != nil {
		return response{}, e
	}
	old, e := Get(f, q.Name)
	var s Site
	if q.Base != f.Data["sites/"+q.Name+".yaml"] || settings.Decode(q.Spec, &s) != nil {
		return response{}, errors.New("source changed. Check site show")
	}
	s.Name = q.Name
	var tree string
	var git Version
	if q.Action == "repository" {
		if s.On != m.Name || old.On != "" && old.On != m.Name {
			return response{}, errors.New("wrong site machine")
		}
		if err := validateRepo(s); err != nil {
			return response{}, err
		}
		tmp, err := os.MkdirTemp("", "lynk-repo-")
		if err != nil {
			return response{}, err
		}
		defer os.RemoveAll(tmp)
		git, err = fetchTree(ctx, tmp, s)
		if err != nil {
			return response{}, err
		}
		tree = filepath.Join(tmp, "tree")
	} else if e != nil || old.SourceMachine != m.Name || old.SourceFolder == "" || s.SourceFolder != old.SourceFolder || s.On != old.On || s.Repo != "" {
		return response{}, errors.New("source changed. Check site show")
	}
	p, src, srv, e := plan(&cli.Ctx{Context: ctx, Node: m.Node, By: q.By}, f, s, tree)
	if e != nil {
		return response{}, e
	}
	src.v.Note = q.Version.Note
	if s.Repo != "" {
		src.v.Repo, src.v.Ref, src.v.Dir = s.Repo, git.Ref, s.Dir
		src.v.Commit = git.Commit
		src.v.Note = strings.TrimSpace(git.Note + " " + src.v.Note)
		p.Found = append([]string{"Repository " + s.Repo + " " + s.Dir, git.Note}, p.Found...)
	}
	if q.Dry {
		return response{Plan: &p}, nil
	}
	q.Action = "publish"
	q.Spec = settings.Encode(p.Site)
	q.Version = src.v
	q.Server = srv
	body := src.stream()
	defer body.Close()
	ans, e := send(ctx, m.Node, s.On, q, body)
	ans.Plan = &p
	return ans, e
}
func mergeEnv(path string, patch []byte, remove []string) ([]byte, error) {
	old, e := os.ReadFile(path)
	if e != nil && !os.IsNotExist(e) {
		return nil, e
	}
	lines := map[string]string{}
	for _, data := range [][]byte{old, patch} {
		if _, e = envNames(data); e != nil {
			return nil, e
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			line = strings.TrimSpace(line)
			if k, _, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
				lines[k] = line
			}
		}
	}
	for _, key := range remove {
		if !envKey.MatchString(key) {
			return nil, errors.New("use --rm KEY")
		}
		delete(lines, key)
	}
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(lines)) {
		b.WriteString(lines[k] + "\n")
	}
	if b.Len() >= 1<<20 {
		return nil, errors.New("keep env values under 1 MB")
	}
	return []byte(b.String()), nil
}

type copyInfo struct {
	Files     int       `json:"files"`
	Version   int       `json:"version"`
	NeedsKeys bool      `json:"needs_keys"`
	Damaged   bool      `json:"damaged"`
	ID        string    `json:"id"`
	Time      time.Time `json:"time"`
	Machine   string    `json:"machine"`
	Size      int64     `json:"size"`
}

type summary struct {
	copyInfo
	Checksum         string
	Length, Modified int64
}

func writeManifest(dir string, s snapshot) error {
	b, e := json.Marshal(s)
	if e != nil {
		return e
	}
	file := filepath.Join(dir, "manifest.json")
	if e = node.WriteFile(file, b); e != nil {
		return e
	}
	info, e := os.Stat(file)
	if e != nil {
		return e
	}
	return node.WriteJSON(filepath.Join(dir, "summary.json"), describeManifest(s, b, info))
}
func describeManifest(s snapshot, b []byte, info os.FileInfo) summary {
	v := summary{Checksum: fmt.Sprintf("%x", sha256.Sum256(b)), Length: info.Size(), Modified: info.ModTime().UnixNano()}
	v.Version = s.Code
	v.NeedsKeys = s.NeedsEnv
	for _, list := range s.Folders {
		for _, entry := range list {
			v.Size += entry.Size
			v.Files++
		}
	}
	return v
}
func readManifest(dir string, s *snapshot) error {
	var v summary
	file := filepath.Join(dir, "summary.json")
	if e := read(file, &v); e != nil {
		return e
	}
	b, e := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if e != nil || fmt.Sprintf("%x", sha256.Sum256(b)) != v.Checksum || json.Unmarshal(b, s) != nil {
		v.Damaged = true
		_ = node.WriteJSON(file, v)
		return fmt.Errorf("damaged manifest %s", filepath.Base(dir))
	}
	return nil
}
func (m *manager) copies(dir string, names []string) []copyInfo {
	out := []copyInfo{}
	for _, id := range slices.Backward(names) {
		var v summary
		info, e := os.Stat(filepath.Join(dir, id, "manifest.json"))
		root := filepath.Join(dir, id)
		file := filepath.Join(root, "summary.json")
		if read(file, &v) != nil || e != nil || info.Size() != v.Length || info.ModTime().UnixNano() != v.Modified {
			var snap snapshot
			b, err := os.ReadFile(filepath.Join(root, "manifest.json"))
			if e != nil || err != nil || v.Checksum != "" && fmt.Sprintf("%x", sha256.Sum256(b)) != v.Checksum || json.Unmarshal(b, &snap) != nil || snap.Folders == nil {
				v.Damaged = true
			} else {
				v = describeManifest(snap, b, info)
				_ = node.WriteJSON(file, v)
			}
		}
		v.ID = id
		v.Machine = m.Name
		v.Time, _ = time.Parse(stamp, id)
		out = append(out, v.copyInfo)
	}
	return out
}
func maskConfig(v any) {
	switch a := v.(type) {
	case object:
		for k, v := range a {
			switch k {
			case "environment", "args", "labels":
				names := []string{}
				switch values := v.(type) {
				case object:
					names = slices.Sorted(maps.Keys(values))
				case []any:
					for _, x := range values {
						if line, ok := x.(string); ok {
							key, _, _ := strings.Cut(line, "=")
							names = append(names, key)
						}
					}
				}
				a[k] = names
			case "Password", "PageToken", "dockerfile_inline":
				delete(a, k)
			default:
				maskConfig(v)
			}
		}
	case []any:
		for _, item := range a {
			maskConfig(item)
		}
	}
}
func scrubValues(v any, mask func(string) string) {
	switch a := v.(type) {
	case object:
		for k, v := range a {
			if str, ok := v.(string); ok {
				a[k] = mask(str)
			} else {
				scrubValues(v, mask)
			}
		}
	case []any:
		for i, v := range a {
			if str, ok := v.(string); ok {
				a[i] = mask(str)
			} else {
				scrubValues(v, mask)
			}
		}
	}
}
func (j *job) files(s Site) map[string]string {
	out := map[string]string{}
	add := func(name string, v any) {
		if name != "compose.json" {
			maskConfig(v)
		}
		b, e := json.MarshalIndent(v, "", "  ")
		if e == nil {
			out[name] = string(b)
		}
	}
	var doc object
	if j.live.File != "" && read(j.live.File, &doc) == nil {
		maskConfig(doc)
		scrubValues(doc, func(v string) string { return redact(j.Node, j.name, v) })
		add("compose.json", doc)
	}
	var live object
	if read(j.path("live.json"), &live) == nil {
		add("live.json", live)
	}
	if srv, ok := j.savedServer(); ok {
		add("server.json", object{
			"unit":    srv.Unit,
			"dir":     srv.Dir,
			"command": redact(j.Node, j.name, srv.Command),
			"env":     slices.Sorted(maps.Keys(srv.Env)),
		})
	}
	b, e := config(j.Node)
	var cfg struct {
		Apps struct {
			HTTP struct{ Servers map[string]object }
		}
	}
	if s.Public && active(s) {
		f := j.Settings()
		if m, err := f.Machine(s.On); err == nil {
			raw, _ := json.Marshal(publicRule(f, s, m))
			var v object
			if json.Unmarshal(raw, &v) == nil {
				add("public.json", v)
			}
		}
	}
	if e == nil && json.Unmarshal(b, &cfg) == nil {
		if server := cfg.Apps.HTTP.Servers["private"+strconv.Itoa(s.Port)]; server != nil {
			add("gateway.json", server)
		}
	}
	return out
}
func fetchDetails(c *cli.Ctx, s Site, base string, st *State) (map[string]string, []copyInfo) {
	ctx, cancel := context.WithTimeout(c, 10*time.Second)
	defer cancel()
	files := map[string]string{}
	ans, e := send(ctx, c.Node, s.On, request{Action: "files", Name: s.Name, Spec: settings.Encode(s), Base: base}, nil)
	if e != nil {
		c.Note("Cannot read generated files on %s. %v", s.On, e)
	} else if ans.Files != nil {
		files = ans.Files
		*st = ans.State
	}
	copies := []copyInfo{}
	if b := s.Backup; b != nil {
		ctx, cancel := context.WithTimeout(c, 10*time.Second)
		defer cancel()
		if e := c.Node.JSON(ctx, b.To, "GET", "/site/copy/"+s.Name+"?copies=1&dir="+url.QueryEscape(b.Dir), nil, &copies); e != nil {
			c.Note("Cannot list backups on %s. %v", b.To, e)
		}
	}
	return files, copies
}

func printDetails(c *cli.Ctx, s Site, st State, files map[string]string, copies []copyInfo) {
	for _, v := range st.Versions {
		if v.N == s.Version && v.Repo != "" {
			c.Say("Version %d  %s#%s  %s", v.N, v.Repo, v.Ref, v.Commit)
			c.Set("repo", v.Repo)
			c.Set("ref", v.Ref)
			c.Set("commit", v.Commit)
		}
	}
	c.Set("files", files)
	c.Set("before", st.Before)
	for _, p := range st.Before {
		c.Say("Previous data  %s", p)
	}
	for _, k := range slices.Sorted(maps.Keys(files)) {
		c.Say("%s\n%s", k, files[k])
	}
	c.Set("backups", copies)
	for _, v := range copies {
		if v.Damaged {
			c.Say("Damaged backup %s on %s", v.ID, v.Machine)
			continue
		}
		c.Say("Backup %s on %s  %d bytes  --copy %s", v.Time.Format(time.RFC3339), v.Machine, v.Size, v.ID)
	}
}
