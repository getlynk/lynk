package site

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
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

const journal = "journal.json"

type restoreRecord struct {
	Update    *upgrade `json:",omitempty"`
	Step      string
	Static    bool
	Move      bool
	Protected []string
	Next      *deployment
	Spec      string
	Helper    string
	Stage     string
	Folders   []string
	Original  map[string][]entry
}

func stageArgs(script, stage, dir string, dirs []string, desktop bool) []string {
	a := []string{script, "restore", stage, special(desktop)}
	for _, path := range dirs {
		if strings.HasPrefix(path, dir+"/") {
			a = append(a, strings.TrimPrefix(path, dir+"/"))
		}
	}
	return a
}
func (j *job) record() restoreRecord { var r restoreRecord; _ = read(j.path(journal), &r); return r }
func (j *job) mark(r restoreRecord, step string) error {
	r.Step = step
	if err := node.WriteJSON(j.path(journal), r); err != nil {
		return err
	}
	return syncDir(j.dir)
}
func syncDir(dir string) error {
	f, e := os.Open(dir)
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}
func (j *job) closed(r restoreRecord) error {
	if e := j.remember(r); e != nil {
		return e
	}
	for _, dir := range r.Folders {
		p := filepath.Join(dir, r.Stage)
		if !slices.Contains(j.st.Before, p) {
			j.st.Before = append(j.st.Before, p)
		}
	}
	j.st.Undo = false
	if j.st.State == "waiting" && r.Next == nil {
		j.st.State = "stopped"
		j.st.Text = ""
	}
	if err := node.WriteJSON(j.path("state.json"), j.st); err != nil {
		return err
	}
	j.tell()
	if err := os.Remove(j.path(journal)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return syncDir(j.dir)
}
func (j *job) commit(r restoreRecord) error {
	if err := j.mark(r, "live"); err != nil {
		return err
	}
	if r.Next != nil {
		if err := node.WriteJSON(j.path("live.json"), r.Next); err != nil {
			return err
		}
		j.live = *r.Next
		if err := j.applyUpgrade(r.Update); err != nil {
			return err
		}
	}
	if err := j.closed(r); err != nil {
		return err
	}
	if r.Move && r.Stage != "" && !r.Static {
		j.finishUploads(context.Background(), r.Stage)
	}
	return nil
}
func (j *job) finishRestore(ctx context.Context, s Site, q request) error {
	ctx = context.WithoutCancel(ctx)
	if active(s) {
		if q.Action == "" {
			q.Action = "restore"
		}
		if err := j.deploy(ctx, q, &s, nil); err != nil {
			if !containerized(s) || j.record().Next != nil {
				return err
			}
			if e := j.undoRestore(ctx, s); e != nil {
				return errors.Join(err, e)
			}
			return fmt.Errorf("site failed to start. Put the previous data back. %w", err)
		}
	}
	if exists(j.path(journal)) {
		return j.commit(j.record())
	}
	j.tell()
	return nil
}
func (j *job) undoRestore(ctx context.Context, s Site) error {
	if err := mounted(s); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	rec := j.record()
	if rec.Step == "live" || rec.Next != nil || rec.Stage == "" || filepath.Base(rec.Stage) != rec.Stage || !strings.HasPrefix(rec.Stage, ".lynk-before-") {
		return errors.New("no interrupted restore to undo")
	}
	if rec.Helper != "" {
		release, e := j.reserveHelper(ctx, rec.Helper)
		if e != nil {
			return e
		}
		defer release()
		rec.Helper = ""
		if e = j.mark(rec, rec.Step); e != nil {
			return e
		}
	}
	if rec.Step == "staged" {
		// Creating the stage touched the mount root. No swap has run, so
		// leave the live folder's attributes alone.
		for dir, root := range rec.Original {
			if exists(filepath.Join(dir, rec.Stage)) {
				if err := restoreHostMetadata(dir, root, false); err != nil {
					return err
				}
			}
		}
		return j.closed(rec)
	}
	if j.live.Version != 0 {
		if err := j.stop(ctx); err != nil {
			return err
		}
	}
	if rec.Static {
		base := j.path(rec.Stage)
		old := filepath.Join(base, "old")
		if exists(old) {
			if exists(j.path("data")) {
				if err := os.Rename(j.path("data"), filepath.Join(base, "new")); err != nil {
					return err
				}
			}
			if err := os.Rename(old, j.path("data")); err != nil {
				return err
			}
		}
		return j.closed(rec)
	}
	// A failed start may have left containers outside the live slot.
	entries, _ := os.ReadDir(j.path("runs"))
	for _, v := range entries {
		file := j.path("runs", v.Name(), "compose.json")
		if exists(file) {
			if e := down(ctx, j.Node, j.name, deployment{Slot: v.Name(), File: file, Profiles: []string{"*"}}); e != nil {
				return e
			}
		}
	}
	for _, dir := range slices.Backward(rec.Folders) {
		script := "test -d \"$1/old\" || exit 0\n" + undoScript
		if err := j.transferStage(ctx, dir, rec, script, nil); err != nil {
			return err
		}
		if root := rec.Original[dir]; root != nil {
			if e := restoreHost(dir, root); e != nil {
				return e
			}
		}
	}
	return j.closed(rec)
}
func (j *job) cleanBefore(ctx context.Context, s Site) error {
	ctx = context.WithoutCancel(ctx)
	if err := mounted(s); err != nil {
		return err
	}
	if exists(j.path(journal)) {
		return errors.New("undo the interrupted restore first")
	}
	return j.cleanSaved(ctx)
}
func listCopies(ctx context.Context, n *node.Node, name, on, dir string) ([]copyInfo, error) {
	var list []copyInfo
	if on == "" {
		return nil, errors.New("choose a backup machine with --from")
	}
	err := n.JSON(ctx, on, "GET", "/site/copy/"+name+"?copies=1&dir="+url.QueryEscape(dir), nil, &list)
	return list, err
}

func (m *manager) stopMoved(ctx context.Context) {
	dirs, _ := os.ReadDir(m.Data("sites"))
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		root := m.Data("sites", dir.Name())
		if !exists(m.Data("incoming", dir.Name(), "from")) && !exists(filepath.Join(root, "live.json")) && !exists(filepath.Join(root, journal)) && !exists(filepath.Join(root, "state.json")) {
			continue
		}
		if s, e := Get(m.Settings(), dir.Name()); e == nil && s.On == m.Name {
			continue
		}
		j := m.lock(dir.Name())
		if j == nil {
			continue
		}
		if f, e := m.Newest(ctx); e == nil {
			if current, e := Get(f, j.name); (e == nil && current.On != m.Name) || f.Data["sites/"+j.name+".yaml"] == "" {
				var from string
				if e == nil && read(filepath.Join(j.moveCache(), "from"), &from) == nil && from != "" && current.On != from {
					if j.record().Move {
						j.failedMove(ctx, current)
					}
					if !exists(j.path(journal)) {
						j.finishUploads(ctx, "")
						os.RemoveAll(j.moveCache())
					}
				}
				if j.live.Version != 0 {
					if err := j.stop(ctx); err != nil {
						j.report(ctx, "stop", err)
						j.unlock()
						continue
					}
					j.forget()
				}
				if e == nil && current.On != m.Name && exists(j.path("state.json")) && !exists(j.path(journal)) && !exists(j.path("returned")) {
					if err := node.WriteFile(j.path("returned"), nil); err != nil {
						j.report(ctx, "original data", err)
					}

					var original originalData
					_ = read(j.originalPath(), &original)
					if exists(j.path("data")) {
						original.Managed = j.path("data")
					}
					if len(original.Folders) == 0 {
						_ = read(j.path("folders.json"), &original.Folders)
					}
					if original.Managed != "" || len(original.Folders) > 0 {
						if err := node.WriteJSON(j.originalPath(), original); err != nil {
							j.report(ctx, "original data", err)
						}
					}
				}
			}
		}
		j.unlock()
	}
}
func gone(c *cli.Ctx, f settings.Files, s Site, q request) error {
	if q.Action == "rm" {
		if q.Data {
			return errors.New("--gone cannot remove data")
		}
		_, err := c.Node.Save(c, c.By, "forget "+s.Name, func(now settings.Files) (map[string]string, error) {
			key := "sites/" + s.Name + ".yaml"
			if now.Data[key] != q.Base {
				return nil, errors.New("site changed")
			}
			return removed(now, s.Name), nil
		})
		if err == nil {
			c.Say("Forgot %s. Kept all data on %s.", s.Name, s.On)
		}
		return err
	}
	if q.Dest == s.On || s.Kind == "proxy" {
		return errors.New("choose a different machine for a folder site")
	}
	q.From = q.Dest
	if s.Backup != nil {
		q.From = s.Backup.To
		q.Dir = s.Backup.Dir
	}
	copies, e := listCopies(c, c.Node, s.Name, q.From, q.Dir)
	if e != nil {
		return e
	}
	if len(copies) == 0 {
		return cli.Fix("backup_missing", "no backup found", "lynk site show "+s.Name, false)
	}
	found := false
	for _, v := range copies {
		if v.Damaged {
			c.Note("Skipping damaged backup %s", v.ID)
			continue
		}
		if q.Copy == "" || q.Copy == v.ID {
			q.Copy = v.ID
			found = true
			break
		}
	}
	if !found {
		return cli.Fix("backup_missing", "no matching intact backup", "lynk site show "+s.Name, false)
	}
	old := s.On
	var spec backupSpec
	if e = c.Node.JSON(c, q.From, "GET", "/site/copy/"+s.Name+"?dir="+url.QueryEscape(q.Dir)+"&copy="+url.QueryEscape(q.Copy)+"&spec=1", nil, &spec); e != nil {
		return e
	}
	var saved Site
	if spec.Code == 0 || settings.Decode(spec.Spec, &saved) != nil || saved.Version != spec.Code {
		return errors.New("backup has no matching site settings")
	}
	saved.Name = s.Name
	saved.WaitFor = s.WaitFor
	if q.Data {
		if err := saved.remap(s.Data); err != nil {
			return err
		}
	}
	s = saved
	s.On = q.Dest
	if s.Backup != nil && (s.Backup.To == s.On || s.Backup.To == old) {
		s.Backup = nil
	}
	for _, other := range All(f) {
		if other.On == s.On && other.Port == s.Port {
			s.Port = freePort(f, s.On)
		}
	}
	if e = expandFolders(c, &s); e != nil {
		return e
	}
	q.Spec = settings.Encode(s)
	q.Action = "preflight"
	if _, e = send(c, c.Node, s.On, q, nil); e != nil {
		return e
	}
	probe, cancel := context.WithTimeout(c, 5*time.Second)
	defer cancel()
	var answered *node.Failed
	if _, err := send(probe, c.Node, old, request{Name: s.Name, Action: "home"}, nil); err == nil || errors.As(err, &answered) {
		if _, err := send(c, c.Node, old, request{Name: s.Name, By: q.By, Action: "lost", Base: q.Base, Spec: q.Base}, nil); err != nil {
			return err
		}
		now, err := c.Node.Newest(c)
		if err != nil {
			return err
		}
		q.Base = now.Data["sites/"+s.Name+".yaml"]
	}
	q.Action = "recover"
	ans, e := follow(c, s.On, q, nil)
	if e != nil {
		return e
	}
	if ans.Text != "" {
		c.Say("%s", ans.Text)
	}
	c.Set("site", ans.Site)
	c.Set("state", ans.State)
	c.Set("address", Address(f, s))
	c.Say("Recovered %s on %s from %s. Data on %s stays there.", Address(f, s), s.On, q.Copy, old)
	if len(ans.State.Env) > 0 {
		c.Say("The keys came with the backup.")
	} else if spec.NeedsEnv {
		c.Say("Keys were missing. The site is stopped. Set them with site env before starting.")
	} else {
		c.Say("This copy had no keys.")
	}
	if s.Backup == nil {
		c.Say("Backups are off. Choose a machine with site backup --to.")
	}
	return nil
}

func (j *job) recoverBackup(ctx context.Context, target *Site, q request) error {
	s := *target
	cache := j.path(".gone-" + q.Copy)
	if _, e := time.Parse(stamp, q.Copy); e != nil {
		return errors.New("invalid backup date")
	}
	if e := os.MkdirAll(j.dir, 0700); e != nil {
		return e
	}
	for _, p := range []string{"versions", "env", "live.json", "state.json", journal} {
		if exists(j.path(p)) && (!exists(cache) || p == "live.json" || p == journal) {
			return errors.New("destination already has a copy")
		}
	}
	from := "/site/copy/" + s.Name + "?dir=" + url.QueryEscape(q.Dir) + "&copy=" + url.QueryEscape(q.Copy)
	if e := os.MkdirAll(cache, 0700); e != nil {
		return e
	}
	var spec backupSpec
	if e := j.JSON(ctx, q.From, "GET", from+"&spec=1", nil, &spec); e != nil {
		return e
	}
	var keys []byte
	if e := j.JSON(ctx, q.From, "GET", from+"&env=1", nil, &keys); e != nil {
		return e
	}
	if len(keys) > 0 {
		b, e := j.Unseal(keys)
		if e == nil {
			e = node.WriteFile(j.path("env"), b)
		}
		if e != nil {
			return e
		}
	}
	if len(keys) == 0 && spec.NeedsEnv {
		s.Stopped = time.Now()
		*target = s
	}
	if !exists(j.version(s.Version)) {
		r, e := j.sourceDownload(ctx, q.From, from+"&code=1", filepath.Join(cache, "source"), spec.SourceHash)
		if e != nil {
			return e
		}
		defer r.Close()
		dir, err := os.MkdirTemp(cache, "code-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		if e = extract(r, dir, true); e != nil {
			return e
		}
		if e = os.MkdirAll(j.path("versions"), 0700); e != nil {
			return e
		}
		if e = os.Rename(dir, j.version(s.Version)); e != nil {
			return e
		}
	}
	var v release
	if read(filepath.Join(j.version(s.Version), "version.json"), &v) != nil || v.N != s.Version {
		return errors.New("backup version differs. Publish the source again")
	}
	j.st.Versions = []Version{v.Version}
	j.movedFolders(v.Left)
	stopped := s
	stopped.Stopped = time.Now()
	paths := j.folders(s, false)
	marker := filepath.Join(cache, "restored")
	if exists(marker) {
		var filled map[string]string
		if read(marker, &filled) != nil || !maps.Equal(paths, filled) {
			return node.Fix("backup_folders", "backup already restored to different folders. Retry with the original --data paths", "lynk site show "+s.Name, false)
		}
	} else {
		if e := j.restore(ctx, stopped, q); e != nil {
			return e
		}
		if e := node.WriteJSON(marker, paths); e != nil {
			return e
		}
	}
	ctx = context.WithoutCancel(ctx)
	if e := j.save(ctx, q, stopped); e != nil {
		return e
	}
	*target = stopped
	j.st.State = "stopped"
	os.RemoveAll(cache)
	j.tell()
	if active(s) {
		q.Base = settings.Encode(stopped)
		if err := j.deploy(ctx, q, &s, nil); err != nil {
			j.st.State = "stopped"
			j.st.Text = err.Error()
			j.tell()
			return fmt.Errorf("recovered on %s and stopped. Check site logs, then use site set or start: %w", j.Name, err)
		}
		*target = s
	}
	return nil
}
func (j *job) failedMove(ctx context.Context, s Site) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	f, e := j.Newest(ctx)
	if e != nil {
		return
	}
	current, e := Get(f, s.Name)
	if e != nil || current.On == j.Name || exists(j.path("live.json")) {
		return
	}
	if rec := j.record(); rec.Step != "" {
		if rec.Step == "live" {
			_ = j.commit(rec)
			return
		}
		rec.Next = nil
		if rec.Stage == "" {
			os.Remove(j.path(journal))
		} else {
			if j.mark(rec, rec.Step) != nil {
				return
			}
			if e := j.undoRestore(ctx, s); e != nil {
				j.report(ctx, "move", e)
				return
			}
		}
	}
	if caches, _ := filepath.Glob(j.path(".gone-*")); len(caches) > 0 {
		return
	}
	if exists(j.dir) {
		if err := j.archive("failed-moves"); err != nil {
			j.report(ctx, "move", err)
		}
	}
}

// discard removes a copy that was set aside. Its files can belong to the users inside the containers.
func (j *job) discard(ctx context.Context, dir string) error {
	if os.RemoveAll(dir) == nil {
		return nil
	}
	if data := filepath.Join(dir, "data"); exists(data) {
		prepareDelete(data)
		if e := j.volume(ctx, data, true, nil, nil, `find . -mindepth 1 -maxdepth 1 -exec rm -rf -- {} +`); e != nil {
			return e
		}
	}
	return os.RemoveAll(dir)
}

func (j *job) resolve(ctx context.Context, s Site) {
	r := j.record()
	if r.Step == "live" {
		_ = j.commit(r)
		return
	}
	if r.Step == "swapping" || r.Step == "staged" {
		if err := j.undoRestore(ctx, s); err != nil {
			j.report(ctx, "undo", err)
		}
		return
	}
	if r.Next != nil || r.Move {
		f, e := j.Newest(ctx)
		if e != nil {
			return
		}
		current, e := Get(f, j.name)
		if e != nil {
			return
		}
		if current.On != j.Name {
			j.failedMove(ctx, current)
			return
		}
		if r.Move || r.Spec == settings.Encode(current) {
			if r.Update == nil && r.Next != nil && !slices.ContainsFunc(j.st.Versions, func(v Version) bool { return v.N == r.Next.Version }) {
				var saved release
				if read(filepath.Join(j.version(r.Next.Version), "version.json"), &saved) == nil {
					j.st.Versions = append(j.st.Versions, saved.Version)
				}
			}
			_ = j.commit(r)
			return
		}
		if r.Stage == "" {
			os.Remove(j.path(journal))
			return
		}
		r.Next = nil
		_ = j.mark(r, r.Step)
	}
}

type backupSpec struct {
	Spec       string
	Code       int
	NeedsEnv   bool
	SourceHash string
}

// A power cut can leave a bad prefix even when the length is right.
func (j *job) sourceDownload(ctx context.Context, from, path, dest, want string) (io.ReadCloser, error) {
	for attempt := 0; attempt < 2; attempt++ {
		r, err := j.download(ctx, from, path, dest)
		if err != nil || want == "" {
			return r, err
		}
		h := sha256.New()
		_, err = io.Copy(h, r)
		if err = errors.Join(err, r.Close()); err != nil {
			return nil, err
		}
		if fmt.Sprintf("%x", h.Sum(nil)) == want {
			return os.Open(dest)
		}
		if err = os.Remove(dest); err != nil {
			return nil, err
		}
	}
	return nil, errors.New("damaged site source. Choose another backup")
}

// Keep the prefix of an interrupted transfer until the recovery commits.
func (j *job) download(ctx context.Context, from, path, dest string) (io.ReadCloser, error) {
	if exists(dest) {
		return os.Open(dest)
	}
	f, e := os.OpenFile(dest+".part", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	offset, e := f.Seek(0, io.SeekEnd)
	if e != nil {
		return nil, e
	}
	r, e := j.Peer(ctx, from, "GET", path+"&offset="+strconv.FormatInt(offset, 10), nil, nil)
	if e != nil {
		return nil, e
	}
	defer r.Body.Close()
	if _, e = io.Copy(f, r.Body); e != nil {
		return nil, e
	}
	if e = f.Sync(); e != nil {
		return nil, e
	}
	if e = os.Rename(dest+".part", dest); e != nil {
		return nil, e
	}
	return os.Open(dest)
}

type resumeWriter struct {
	io.Writer
	skip int64
}

func (w *resumeWriter) Write(p []byte) (int, error) {
	n := min(int64(len(p)), w.skip)
	w.skip -= n
	if n == int64(len(p)) {
		return len(p), nil
	}
	k, e := w.Writer.Write(p[n:])
	return int(n) + k, e
}
