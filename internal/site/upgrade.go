package site

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

// A service may change names or share its folder. What matters is the
// folder on disk and where the application can find it.
type DataMount struct {
	Folder
	Name    string `json:"name"`
	Managed string `json:"managed,omitempty"` // relative to this machine's site data
}

type upgrade struct {
	Mounts, Left []DataMount
	Keys         []KeyNeed
	Version      Version
	doc          object
	names        map[string]string
	old          Site
	before       []DataMount
}

func (j *job) relativeNames(doc model) map[string]string {
	names := map[string]string{}
	for _, svc := range doc.Services {
		mounts, _ := svc["volumes"].([]any)
		for _, raw := range mounts {
			v, _ := raw.(object)
			src, _ := v["source"].(string)
			if v["type"] == "bind" && filepath.IsLocal(src) && v["read_only"] != true {
				names[managedPath(j.Node, j.name, "relative", src)] = "./" + filepath.Clean(src)
			}
		}
	}
	return names
}
func (j *job) dataMounts(doc object, profiles []string, names map[string]string) []DataMount {
	var out []DataMount
	services, _ := doc["services"].(object)
	for _, key := range slices.Sorted(maps.Keys(services)) {
		svc, _ := services[key].(object)
		if ps, _ := svc["profiles"].([]any); len(ps) > 0 && !slices.ContainsFunc(ps, func(p any) bool { return slices.Contains(profiles, fmt.Sprint(p)) }) {
			continue
		}
		mounts, _ := svc["volumes"].([]any)
		for _, raw := range mounts {
			v, _ := raw.(object)
			host, _ := v["source"].(string)
			target, _ := v["target"].(string)
			if v["type"] != "bind" || !filepath.IsAbs(host) || strings.HasPrefix(host, j.path("versions")+"/") {
				continue
			}
			m := DataMount{Folder: Folder{Host: host, Inside: filepath.Clean(target), Read: v["read_only"] == true}, Name: host}
			if rel, ok := strings.CutPrefix(host, j.path("data")+"/"); ok {
				m.Managed = rel
				m.Name = rel
				if names[host] != "" {
					m.Name = names[host]
				}
			}
			if !slices.Contains(out, m) {
				out = append(out, m)
			}
		}
	}
	return out
}

func (j *job) candidate(ctx context.Context, s Site, src, slot string) (upgrade, error) {
	var u upgrade
	if !containerized(s) {
		return u, nil
	}
	doc, err := resolve(ctx, j.Node, s, src)
	if err != nil {
		return u, err
	}
	u.names = j.relativeNames(doc)
	saved, _ := envNames(fileBytes(j.path("env")))
	u.Keys = keyStatus(composeKeys(doc), saved)
	u.doc, err = renderManifest(j.Node, &s, src, slot, doc)
	if err == nil {
		u.Mounts = j.dataMounts(u.doc, webProfiles(u.doc, s.Service+"-"+slot), u.names)
	}
	return u, err
}

func (j *job) previous(ctx context.Context, old Site) ([]DataMount, error) {
	if !containerized(old) || old.On != j.Name || old.Version == 0 {
		return nil, nil
	}
	if j.st.Mounts != nil {
		return j.st.Mounts, nil
	}
	src := filepath.Join(j.version(old.Version), "source")
	if j.live.File == "" {
		// Older stopped sites have the source, but no generated compose.json.
		u, e := j.candidate(ctx, old, src, "old")
		return append(u.Mounts, j.imageFolders()...), e
	}
	var doc object
	if err := read(j.live.File, &doc); err != nil {
		return nil, err
	}
	mounts := j.dataMounts(doc, j.live.Profiles, nil)
	if slices.ContainsFunc(mounts, func(m DataMount) bool { return strings.HasPrefix(m.Managed, ".lynk-relative/") }) {
		if source, e := resolve(ctx, j.Node, old, src); e == nil {
			mounts = j.dataMounts(doc, j.live.Profiles, j.relativeNames(source))
		}
	}
	return mounts, nil
}

// imageFolders holds volumes that an image declared. Compose does not name them, so without a running version only the
// folders themselves tell that they are in use. Where the app found them is unknown then, and Inside stays empty.
func (j *job) imageFolders() []DataMount {
	var out []DataMount
	found, _ := os.ReadDir(j.path("data", ".lynk-image"))
	for _, d := range found {
		rel := ".lynk-image/" + d.Name()
		m := DataMount{Folder: Folder{Host: j.path("data", rel)}, Name: rel, Managed: rel}
		if !slices.ContainsFunc(j.st.Left, func(l DataMount) bool { return l.Host == m.Host }) {
			out = append(out, m)
		}
	}
	return out
}

func writable(mounts []DataMount) bool {
	return slices.ContainsFunc(mounts, func(m DataMount) bool { return !m.Read })
}
func (j *job) hasData(ctx context.Context, path string) bool {
	f, err := os.Open(path)
	if err == nil {
		defer f.Close()
		_, err = f.Readdirnames(1)
	}
	if errors.Is(err, os.ErrPermission) {
		// A database often makes its directory private to its container user.
		var out bytes.Buffer
		err = j.volume(ctx, path, false, nil, &out, "find . -mindepth 1 -maxdepth 1 -printf x -quit")
		return err != nil || out.Len() > 0
	}
	return err != io.EOF && !errors.Is(err, os.ErrNotExist)
}
func (j *job) checkData(ctx context.Context, u *upgrade, previous []DataMount, q request) error {
	u.Left = nil
	mounted := func(m DataMount) bool {
		return slices.ContainsFunc(u.Mounts, func(n DataMount) bool { // A helper that only read a folder may go while the folder keeps its place elsewhere.
			return n.Host == m.Host && (n.Inside == m.Inside || n.Inside == "" || m.Inside == "" || m.Read)
		})
	}
	for _, m := range j.st.Left {
		if !mounted(m) {
			u.Left = append(u.Left, m)
		}
	}
	var missing, flags []string
	for _, m := range previous {
		if mounted(m) || !j.hasData(ctx, m.Host) {
			continue
		}
		if !slices.Contains(u.Left, m) {
			u.Left = append(u.Left, m)
		}
		if slices.Contains(q.DropData, m.Name) {
			continue
		}
		missing = append(missing, fmt.Sprintf("%s at %s (previously mounted at %s)", m.Name, m.Host, cmp.Or(m.Inside, "a volume of the image")))
		flag := "--drop-data " + shellName(m.Name)
		if !slices.Contains(flags, flag) {
			flags = append(flags, flag)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	opts := strings.Join(flags, " ")
	text := "This would leave data behind: " + strings.Join(missing, ", ") + ". Use the old name and mount path again, or repeat with " + opts + " to keep the files on disk without mounting them there."
	return &cli.Problem{Code: "data_left_behind", Text: text, Next: []cli.Next{{Command: q.retry(opts), Why: "Leave the data on disk without its old mount", Ask: true}}}
}

var simpleArg = regexp.MustCompile(`^[a-zA-Z0-9_/.-]+$`)

func shellName(v string) string {
	if simpleArg.MatchString(v) {
		return v
	}
	return "'" + strings.ReplaceAll(v, "'", "'\\''") + "'"
}

// The caller puts these flags after the command it was given. See onward.
func (q request) retry(flags string) string {
	return "lynk site " + q.Action + " " + q.Name + " " + flags
}

// onward keeps the source and settings of the refused command in the one offered next.
func onward(c *cli.Ctx, verb string, err error) error {
	var p *cli.Problem
	if errors.As(err, &p) && slices.Contains([]string{"data_left_behind", "backup_failed"}, p.Code) {
		for i, next := range p.Next {
			if flags, ok := strings.CutPrefix(next.Command, "lynk site "+verb+" "+c.Text("name")+" "); ok {
				p.Next[i].Command = again(c, verb, flags)
			}
		}
	}
	return err
}

// A Dockerfile or a pulled image may declare volumes that were unknown in the plan.
func (p *Plan) finish(ans response) {
	p.Keys = ans.State.Keys
	if ans.Site.Backup == nil && writable(ans.State.Mounts) && !slices.Contains(p.Warnings, noBackup(ans.Site.Name)) {
		p.Warnings = append(p.Warnings, noBackup(ans.Site.Name))
	}
}
func noBackup(name string) string {
	return "Writable data has no backup. Run lynk site set " + name + " --to MACHINE --when '0 3 * * *'."
}

// Only send Compose files for the plan. Use the host's Compose version,
// paths and saved key names, even when the source machine has no Docker.
func preview(c *cli.Ctx, f settings.Files, p *Plan, src source) {
	s := p.Site
	old, _ := Get(f, s.Name)
	if !containerized(s) && !containerized(old) {
		return
	}
	var body io.ReadCloser
	if s.Kind == "stack" {
		files := map[string]bool{}
		if e := checkIncludes(src.dir, s.Compose, files); e != nil {
			p.Warnings = append(p.Warnings, e.Error())
			return
		}
		src.files = slices.DeleteFunc(slices.Clone(src.files), func(file string) bool { return !files[file] })
		body = src.stream()
		defer body.Close()
	}
	q := request{Action: "plan", Name: s.Name, Spec: settings.Encode(s), Base: f.Data["sites/"+s.Name+".yaml"]}
	ans, e := send(c, c.Node, s.On, q, body)
	if e != nil {
		p.Warnings = append(p.Warnings, "Could not check the keys and data on "+s.On+". "+e.Error())
		return
	}
	if ans.Plan != nil {
		p.Keys = ans.Plan.Keys
		p.Warnings = append(p.Warnings, ans.Plan.Warnings...)
	}
}

// Image volumes become known only after pulling or building the image.
func knownMounts(before []DataMount, s Site) []DataMount {
	if !containerized(s) {
		return before
	}
	return slices.DeleteFunc(slices.Clone(before), func(m DataMount) bool { return strings.HasPrefix(m.Managed, ".lynk-image/") })
}

func (j *job) preview(ctx context.Context, q request, old, s Site, r io.Reader) (response, error) {
	src, e := os.MkdirTemp("", "lynk-site-plan-")
	if e != nil {
		return response{}, e
	}
	defer os.RemoveAll(src)
	if s.Kind == "stack" {
		if e = extract(r, src, false); e != nil {
			return response{}, e
		}
	}
	u, e := j.candidate(ctx, s, src, "plan")
	if e != nil {
		return response{}, e
	}
	p := Plan{Keys: u.Keys}
	for _, need := range []string{"required", "wanted"} {
		if problem := missingKeys(s, u.Keys, need); problem != nil {
			p.Warnings = append(p.Warnings, problem.Text)
		}
	}
	before, e := j.previous(ctx, old)
	if e != nil {
		return response{}, e
	}
	if s.Backup == nil && (writable(u.Mounts) || writable(before)) {
		p.Warnings = append(p.Warnings, noBackup(s.Name))
	}
	before = knownMounts(before, s)
	if e = j.checkData(ctx, &u, before, q); e != nil {
		p.Warnings = append(p.Warnings, e.Error())
	}

	return response{Plan: &p}, nil
}

// A move carries state.json. Recovery on another machine only has the
// release from the backup. Managed folders travel with both.
func (j *job) movedFolders(left []DataMount) {
	j.st.Mounts = nil
	j.st.Left = left
	for i, m := range left {
		if m.Managed != "" {
			j.st.Left[i].Host = j.path("data", m.Managed)
		}
	}
}

func (j *job) applyUpgrade(u *upgrade) error {
	if u == nil {
		return nil
	}
	if v := u.Version; v.N != 0 {
		file := filepath.Join(j.version(v.N), "version.json")
		var saved release
		if err := read(file, &saved); err != nil {
			return err
		}
		if saved.Copy != v.Copy || !slices.Equal(saved.Left, u.Left) {
			saved.Copy = v.Copy
			saved.Left = u.Left
			if err := node.WriteJSON(file, saved); err != nil {
				return err
			}
		}
		if i := slices.IndexFunc(j.st.Versions, func(old Version) bool { return old.N == v.N }); i >= 0 {
			j.st.Versions[i] = v
		} else {
			j.st.Versions = append(j.st.Versions, v)
		}
	}
	j.st.Mounts, j.st.Left, j.st.Keys = u.Mounts, u.Left, u.Keys
	return nil
}

func (j *job) savedVersion(n int) Version {
	for _, v := range j.st.Versions {
		if v.N == n {
			return v
		}
	}
	return Version{N: n}
}

// Only exported fields of upgrade go in the journal. Never persist the
// resolved model or a second copy of the previous site's settings there.
func (j *job) checkUpgrade(ctx context.Context, q request, s Site, src, slot string) (upgrade, error) {
	u, err := j.candidate(ctx, s, src, slot)
	if err != nil {
		return u, err
	}
	if missing := missingKeys(s, u.Keys, "required"); missing != nil {
		j.st.Keys = u.Keys
		j.tell()
		return u, missing
	}
	if q.Base != "" && !slices.Contains([]string{"receive", "recover", "restore"}, q.Action) {
		if err = settings.Decode(q.Base, &u.old); err != nil {
			return u, err
		}
		u.old.Name = j.name
		if u.before, err = j.previous(ctx, u.old); err != nil {
			return u, err
		}
	}
	switch q.Action {
	case "publish":
		u.Version = q.Version
	case "rollback", "set":
		u.Version = j.savedVersion(s.Version)
		u.Version.Copy = ""
	}
	err = j.checkData(ctx, &u, knownMounts(u.before, s), q)
	return u, err
}
func (j *job) backupUpgrade(ctx context.Context, q request, old Site, paused *bool) (string, error) {
	id, e := j.backupFor(ctx, old, paused)
	if e == nil {
		return id, nil
	}
	return "", &cli.Problem{Code: "backup_failed", Err: e, Text: "Backup on " + old.Backup.To + " failed: " + e.Error() + ". Fix the backup or repeat with --no-backup.", Next: []cli.Next{{Command: q.retry("--no-backup"), Why: "Upgrade without a fresh backup", Ask: true}}}
}

func changedData(q request, b *Backup, id string, err error) error {
	cmd := "lynk site restore " + q.Name + " --copy " + id
	var old Site
	if settings.Decode(q.Base, &old) == nil && b != nil {
		if old.Backup == nil || b.To != old.Backup.To {
			cmd += " --from " + b.To
		}
		if b.Dir != "" && (old.Backup == nil || b.Dir != old.Backup.Dir) {
			cmd += " --backup-dir " + shellName(b.Dir)
		}
	}
	return &cli.Problem{Code: "upgrade_failed", Err: err, Text: err.Error() + "\nThe new version may have changed the data. To restore the copy from before this upgrade, run " + cmd, Next: []cli.Next{{Command: cmd, Why: "Replace the current data with the copy from before the upgrade", Ask: true}}}
}

func (j *job) setStopped(ctx context.Context, q request, old, s Site) error {
	if !containerized(s) || slices.Equal(old.Data, s.Data) && old.Service == s.Service {
		return j.save(ctx, q, s)
	}
	before, e := j.previous(ctx, old)
	if e != nil {
		return e
	}
	u, e := j.candidate(ctx, s, filepath.Join(j.version(s.Version), "source"), "plan")
	if e != nil {
		return e
	}
	for _, m := range before {
		if strings.HasPrefix(m.Managed, ".lynk-image/") {
			u.Mounts = append(u.Mounts, m)
		}
	}
	if e = j.checkData(ctx, &u, before, q); e != nil {
		return e
	}
	if e = j.save(ctx, q, s); e != nil {
		return e
	}
	j.st.Left, j.st.Mounts, j.st.Keys = u.Left, u.Mounts, u.Keys
	j.tell()
	return nil
}
