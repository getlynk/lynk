package site

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

func mounted(s Site) error {
	for _, dir := range s.WaitFor {
		real, err := filepath.EvalSymlinks(dir)
		if err != nil || !isMount(real) {
			return fmt.Errorf("mount %s before starting %s", dir, s.Name)
		}
	}
	return nil
}
func tree(t *tar.Writer, dir, prefix string, portable ...bool) error {
	return filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if !e.IsDir() && !e.Type().IsRegular() {
			return fmt.Errorf("cannot copy special file %s", path)
		}
		return add(t, dir, rel, filepath.Join(prefix, rel), portable...)
	})
}
func (j *job) folders(s Site, moving bool) map[string]string {
	paths := map[string]string{"data": j.path("data")}
	for i, v := range s.Data {
		if !v.Read {
			path := v.Host
			if real, e := filepath.EvalSymlinks(path); e == nil {
				path = real
			}
			if slices.Contains(slices.Collect(maps.Values(paths)), path) {
				continue
			}
			paths[fmt.Sprintf("host%d", i)] = path
		}
	}
	if moving {
		for _, key := range []string{"versions", "env", "state.json"} {
			paths[key] = j.path(key)
		}
	}
	return paths
}

var errBackupOwner = errors.New("Backup paused until the hub confirms this machine still hosts the site")

func (j *job) confirmedBackup(ctx context.Context, s Site) (string, error) {
	return j.backupFor(ctx, s, nil)
}
func (j *job) backupFor(ctx context.Context, s Site, paused *bool) (string, error) {
	f, e := j.Newest(ctx)
	if e != nil {
		return "", errBackupOwner
	}
	owner, e := Get(f, j.name)
	if e != nil || owner.On != j.Name {
		return "", errBackupOwner
	}
	return j.saveBackup(ctx, s, paused)
}
func (j *job) backup(ctx context.Context, s Site) (string, error) { return j.saveBackup(ctx, s, nil) }

// During an upgrade deploy owns the stop and the restart on failure. Keep
// its lock throughout so inspect cannot retire the candidate during a copy.
func (j *job) saveBackup(ctx context.Context, s Site, paused *bool) (result string, err error) {
	defer func() {
		if failed := err != nil && !errors.Is(err, errBackupOwner); failed != j.st.BackupFailed {
			j.st.BackupFailed = failed
			j.tell()
		}
		j.diskError(err)
		if err == nil && len(j.omit) == 0 && j.st.DiskError {
			j.st.DiskError = false
			j.tell()
		}
	}()
	end, e := operation(j.Node)
	if e != nil {
		return "", e
	}
	defer end()
	b := s.Backup
	if b == nil || b.To == "" {
		return "", errors.New("choose a backup machine with --to")
	}
	if err := mounted(s); err != nil {
		return "", err
	}
	running := containerized(s) && active(s)
	// Before an upgrade nothing may be running, because the site is stopped or did not come back after a restart. Its data
	// is at rest then, and the copy needs neither a stop nor the hook.
	resting := paused != nil && j.live.File == ""
	if resting {
		if out, e := docker.Output(ctx, j.Node, "ps", "-q", "--filter", "label=com.docker.compose.project=lynk-"+j.name); e != nil || strings.TrimSpace(out) != "" {
			return "", node.Fix("site_problem", "cannot identify the running services. Check the site before backup", "lynk site show "+s.Name, false)
		}
		running = false
	}
	if running && j.live.File == "" {
		return "", node.Fix("site_problem", "cannot identify the running services. Check the site before backup", "lynk site show "+s.Name, false)
	}
	if running {
		if _, busy := j.busy.LoadOrStore("warm/"+s.Name, true); busy {
			return "", errors.New("backup already running")
		}
		defer j.busy.Delete("warm/" + s.Name)
		original := j.Settings().Data["sites/"+s.Name+".yaml"]
		if paused == nil {
			j.unlock()
		}
		var warmErr error
		for range 3 {
			_, warmErr = j.copyData(context.WithValue(ctx, warmKey{}, true), s, "&warm=1")
			if warmErr == nil || ctx.Err() != nil {
				break
			}
			// A changing or removed file invalidates this inventory. Re-scan and
			// link completed records before sending the rest.
		}
		if paused == nil {
			j.relock()
		}
		if warmErr != nil {
			return "", warmErr
		}
		latest, e := j.Newest(ctx)
		if e != nil {
			return "", errBackupOwner
		}
		if original != latest.Data["sites/"+s.Name+".yaml"] || j.live.File == "" {
			return "", errors.New("site changed during backup. Retry")
		}
	}
	if b.Before != "" && !resting {
		svc, cmd, ok := strings.Cut(b.Before, ":")
		if !ok || !serviceName.MatchString(svc) || j.live.File == "" {
			return "", errors.New("use SERVICE:COMMAND on a running stack")
		}
		if _, err := compose(ctx, j.Node, s.Name, j.live, "exec", "-T", svc+"-"+j.live.Slot, "sh", "-c", cmd); err != nil {
			return "", err
		}
	}
	mode := ""
	if running {
		mode = "&final=1"
		if paused != nil {
			*paused = true
		} else {
			start := time.Now()
			defer func() {
				clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.startupWait()+time.Minute)
				defer cancel()
				if e := up(clean, j.Node, s, &j.live); e != nil {
					err = errors.Join(err, e)
				} else {
					err = errors.Join(err, node.WriteJSON(j.path("live.json"), j.live))
				}
				result += fmt.Sprintf("  stopped for %s", time.Since(start).Round(time.Second))
			}()
		}
		if err = down(ctx, j.Node, j.name, j.live); err != nil {
			return "", err
		}
	}
	if paused != nil {
		mode += "&upgrade=1"
	}
	for range 3 {
		result, err = j.copyData(ctx, s, mode)
		if err == nil || ctx.Err() != nil || !strings.Contains(err.Error(), "changed during backup") {
			break
		}
	}
	if err == nil && paused == nil {
		j.st.LastBackup = time.Now()
		j.tell()
	}
	return
}

type warmKey struct{}

func (j *job) copyData(ctx context.Context, s Site, mode string) (string, error) {
	b := s.Backup
	endpoint := "/site/copy/" + s.Name + "?dir=" + url.QueryEscape(b.Dir) + mode
	var prev snapshot
	if err := j.JSON(ctx, b.To, "GET", endpoint+"&list=1", nil, &prev); err != nil {
		return "", err
	}
	if strings.HasPrefix(prev.ID, ".resume-") {
		j.resumed = true
	}
	body, err := j.stream(ctx, s, prev, false)
	if err != nil {
		return "", err
	}
	defer body.Close()
	res, err := j.Peer(ctx, b.To, "PUT", endpoint+fmt.Sprintf("&keep=%d", b.Keep), nil, body)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		return "", err
	}
	id, _, _ := strings.Cut(string(out), " ")
	if _, e := time.Parse(stamp, id); e != nil && !(id == "staged" && strings.Contains(mode, "warm")) {
		return "", fmt.Errorf("%s did not confirm the backup. Try again", b.To)
	}
	if strings.Contains(mode, "&upgrade=") {
		return id, nil
	}
	return b.To + "  " + string(out), nil
}

const stamp = "20060102T150405.000000000Z"

func backups(dir string) []string {
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		if _, err := time.Parse(stamp, e.Name()); err == nil && e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names
}

const copyWait = 10 * time.Second

func (m *manager) copy(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if settings.GoodName(name) != nil {
		http.Error(w, "invalid name", 400)
		return
	}
	dir := m.Data("site-backups", name)
	if root := expandHome(m.Home, r.URL.Query().Get("dir")); root != "" {
		if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" || !exists(root) || safeMount(m.Node, root) != nil {
			http.Error(w, "choose an existing backup folder on the destination disk", 400)
			return
		}
		dir = filepath.Join(root, "lynk-sites", name)
	}
	end, e := operation(m.Node)
	if e != nil {
		node.Reject(w, e, 500)
		return
	}
	defer end()
	if r.URL.Query().Has("copies") {
		node.Reply(w, m.copies(dir, backups(dir)))
		return
	}
	// A copy that was just cut off may still be closing here. Let a retry wait for it.
	for end := time.Now().Add(copyWait); ; time.Sleep(50 * time.Millisecond) {
		if _, loaded := m.busy.LoadOrStore("backup/"+name, true); !loaded {
			break
		}
		if r.Context().Err() != nil || time.Now().After(end) {
			http.Error(w, "backup in use", 409)
			return
		}
	}
	defer m.busy.Delete("backup/" + name)
	if err := m.backupDisk(dir); err != nil {
		node.Reject(w, err, 400)
		return
	}
	warm := filepath.Join(dir, ".warm")
	final := r.URL.Query().Has("final")
	names := backups(dir)
	if r.Method == "DELETE" {
		id := r.URL.Query().Get("copy")
		if !slices.Contains(names, id) {
			http.Error(w, "no such backup", 404)
			return
		}
		if err := os.RemoveAll(filepath.Join(dir, id)); err != nil {
			node.Reject(w, err, 500)
			return
		}
		node.Reply(w, true)
		return
	}

	var prev snapshot
	var previous string
	scrub := r.Method == "GET" && !final
	if r.Method == "PUT" || r.URL.Query().Has("list") {
		for _, id := range slices.Backward(names) {
			if r.Context().Err() != nil {
				return
			}
			root := filepath.Join(dir, id)
			if readManifest(root, &prev) == nil {
				prev.ID = id
				previous = root
				break
			}
		}
	}
	partials, _ := filepath.Glob(filepath.Join(dir, ".resume-*"))
	if r.Method == "PUT" || r.URL.Query().Has("list") {
		var bases snapshot
		if previous != "" {
			bases.overlay(r.Context(), previous, prev, scrub)
		}
		for _, path := range partials {
			if r.Context().Err() != nil {
				return
			}
			if partial, ok := resumedContext(r.Context(), path); ok {
				bases.overlay(r.Context(), path, partial, scrub)
				bases.ID = partial.ID
			}
		}
		if final {
			var temp snapshot
			if readManifest(warm, &temp) != nil {
				http.Error(w, "missing first pass", 409)
				return
			}
			bases.overlay(r.Context(), warm, temp, false)
			bases.ID = "warm"
		}
		if r.Context().Err() != nil {
			return
		}
		prev = bases
	}
	if r.Method == "GET" && r.URL.Query().Has("list") {
		node.Reply(w, prev)
		return
	}
	if r.Method == "GET" || r.Method == "POST" && r.URL.Query().Has("parts") {
		id := r.URL.Query().Get("copy")
		if id == "" {
			for _, v := range m.copies(dir, names) {
				if !v.Damaged {
					id = v.ID
					break
				}
			}
		}
		if !slices.Contains(names, id) {
			http.Error(w, "no such backup. Copies: "+strings.Join(names, ", "), 404)
			return
		}
		root := filepath.Join(dir, id)
		var snap snapshot
		if readManifest(root, &snap) != nil {
			http.Error(w, "cannot read manifest "+id, 500)
			return
		}
		if r.URL.Query().Has("spec") {
			node.Reply(w, backupSpec{snap.Spec, snap.Code, snap.NeedsEnv, snap.SourceHash})
			return
		}
		if r.URL.Query().Has("env") {
			node.Reply(w, snap.Env)
			return
		}
		offset, _ := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
		out := checkedWriter{r.Context(), &resumeWriter{w, max(0, offset)}}
		if r.URL.Query().Has("code") {
			if snap.Code == 0 || !exists(filepath.Join(root, "code")) {
				http.Error(w, "no saved source in this backup", 404)
				return
			}
			tw := tar.NewWriter(out)
			if tree(tw, filepath.Join(root, "code"), ".", true) != nil || tw.Close() != nil {
				panic(http.ErrAbortHandler)
			}
			return
		}
		if r.URL.Query().Has("inventory") {
			node.Reply(w, snap)
			return
		}
		if r.URL.Query().Has("parts") {
			if sendParts(w, r, root, snap) != nil {
				panic(http.ErrAbortHandler)
			}
			return
		}
		if json.NewEncoder(out).Encode(snap) != nil {
			return
		}
		_ = http.NewResponseController(w).Flush()
		for _, key := range slices.Sorted(maps.Keys(snap.Folders)) {
			if err := writeRecords(out, filepath.Join(root, key), snap.Folders[key]); err != nil {
				return
			}
		}
		return
	}
	if r.Method != "PUT" {
		w.WriteHeader(405)
		return
	}
	keep := 7
	fmt.Sscan(r.URL.Query().Get("keep"), &keep)
	if keep < 1 {
		keep = 7
	}
	id := time.Now().UTC().Format(stamp)
	tmp := filepath.Join(dir, ".resume-"+id)
	if err := os.MkdirAll(tmp, 0700); err != nil {
		node.Reject(w, err, 500)
		return
	}
	snap, err := receiveSnapshot(&transferReader{r.Context(), r.Body, &job{manager: m, name: name}, "Backing up"}, tmp, previous, prev, false, false)
	if err != nil {
		node.Reject(w, err, 400)
		return
	}
	const stopped = "stopped before the backup was saved"
	if r.Context().Err() != nil {
		http.Error(w, stopped, 503)
		return
	}
	if err := flushTree(tmp); err != nil {
		node.Reject(w, err, 500)
		return
	}
	if r.Context().Err() != nil {
		http.Error(w, stopped, 503)
		return
	}
	if r.URL.Query().Has("warm") {
		if err := os.RemoveAll(warm); err != nil {
			node.Reject(w, err, 500)
			return
		}
		if err := os.Rename(tmp, warm); err != nil {
			node.Reject(w, err, 500)
			return
		}
		fmt.Fprint(w, "staged")
		return
	}
	if final {
		defer os.RemoveAll(warm)
	}
	// Each group gets its own Keep slots. Older, unmarked copies are regular backups.
	upgrade := r.URL.Query().Has("upgrade")
	if upgrade {
		if err := node.WriteFile(filepath.Join(tmp, "upgrade"), nil); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
	}
	if err := os.Rename(tmp, filepath.Join(dir, id)); err != nil {
		node.Reject(w, err, 500)
		return
	}
	if err := syncDir(dir); err != nil {
		node.Reject(w, err, 500)
		return
	}
	for _, path := range partials {
		if r.Context().Err() != nil {
			break
		}
		os.RemoveAll(path)
	}
	names = slices.DeleteFunc(names, func(old string) bool { return exists(filepath.Join(dir, old, "upgrade")) != upgrade })
	for _, old := range names[:max(0, len(names)+1-keep)] {
		if r.Context().Err() != nil {
			break
		}
		if err := os.RemoveAll(filepath.Join(dir, old)); err != nil {
			node.Reject(w, err, 500)
			return
		}
	}
	fmt.Fprint(w, id)
	if len(snap.Skipped) > 0 {
		fmt.Fprint(w, "  Skipped ", strings.Join(snap.Skipped, ", "))
	}
}
func (j *job) restore(ctx context.Context, s Site, q request) error {
	from := q.From
	if from == "" && s.Backup != nil {
		from = s.Backup.To
	}
	if _, err := j.Find(from); err != nil {
		return err
	}
	f, e := j.Newest(ctx)
	if e != nil {
		return e
	}
	for _, folder := range s.Data {
		if folder.Read {
			continue
		}
		if e = separate(f, j.Name, j.name, folder.Host); e != nil {
			return e
		}
	}
	if exists(j.path(journal)) {
		return node.Fix("restore_interrupted", "undo the interrupted restore first", "lynk site restore "+s.Name+" --undo", true)
	}
	if q.Dir == "" && s.Backup != nil {
		q.Dir = s.Backup.Dir
	}
	path := "/site/copy/" + s.Name + "?dir=" + url.QueryEscape(q.Dir) + "&copy=" + url.QueryEscape(q.Copy)
	into := s
	if len(s.Data) > 0 {
		var spec backupSpec
		if e = j.JSON(ctx, from, "GET", path+"&spec=1", nil, &spec); e != nil {
			return e
		}
		var then Site
		if settings.Decode(spec.Spec, &then) == nil && then.Kind != "" {
			if into.Data, e = inOrder(s.Data, then.Data); e != nil {
				return e
			}
		}
	}
	if q.Skip {
		path += "&skip=1"
	}
	var body io.ReadCloser
	var err error
	if q.Skip || q.Action == "recover" && from != j.Name {
		var clean func()
		body, clean, err = j.fetchRecords(ctx, into, q, from, path)
		if err == nil {
			defer clean()
		}
	} else {
		r, e := j.Peer(ctx, from, "GET", path, nil, nil)
		if e != nil {
			return e
		}
		body = r.Body
	}
	if err != nil {
		return err
	}
	defer body.Close()
	tmp, err := os.MkdirTemp(j.dir, ".restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err = j.receiveData(ctx, into, body, tmp, false); err != nil {
		if active(s) && j.live.Version == 0 && !exists(j.path(journal)) {
			clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.startupWait()+time.Minute)
			defer cancel()
			if restart := j.deploy(clean, q, &s, nil); restart != nil {
				err = errors.Join(err, restart)
			} else {
				err = fmt.Errorf("restore failed. The site is running again on %s: %w", j.Name, err)
			}
		}
		return err
	}
	var snap snapshot
	if read(filepath.Join(tmp, "manifest.json"), &snap) == nil {
		j.skipped = snap.Skipped
	}
	return j.finishRestore(ctx, s, q)
}

// inOrder gives the folders in the order they had when the backup was made, which is how its contents are named.
func inOrder(now, then []Folder) ([]Folder, error) {
	left := slices.Clone(now)
	var out []Folder
	for _, was := range then {
		i := slices.Index(left, was)
		if i < 0 { // a folder that moved. One that did not is for its own place
			i = slices.IndexFunc(left, func(v Folder) bool {
				return v.Inside == was.Inside && v.Read == was.Read && !slices.Contains(then, v)
			})
		}
		switch {
		case i >= 0:
			out = append(out, left[i])
			left = slices.Delete(left, i, i+1)
		case was.Read:
			out = append(out, was) // keeps the count, nothing is written to it
		default:
			return nil, node.Fix("backup_folders", fmt.Sprintf("this backup has data for %s. Give it a folder or choose another backup with --copy", was.Inside), "lynk site set NAME --data HOST:INSIDE", true)
		}
	}
	for _, v := range left {
		if !v.Read {
			return nil, node.Fix("backup_folders", fmt.Sprintf("this backup has no data for %s. Choose a newer one with --copy, or leave that folder out", v.Host), "lynk site set NAME --data HOST:INSIDE", true)
		}
	}
	return append(out, left...), nil
}
func (j *job) receive(ctx context.Context, r io.Reader, s Site) error {
	if err := os.MkdirAll(j.dir, 0700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(j.dir, ".move-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if j.receiving && !containerized(s) {
		if err = j.mark(restoreRecord{Move: true}, "staged"); err != nil {
			return err
		}
	}
	if err = j.receiveData(ctx, s, r, tmp, true); err != nil {
		return err
	}
	for _, key := range []string{"versions", "state.json", "env"} {
		src := filepath.Join(tmp, "site", key)
		if key == "versions" && !exists(src) && j.receiving {
			src = filepath.Join(j.moveCache(), "versions")
		}
		if exists(src) {
			if exists(j.path(key)) {
				return errors.New("destination changed while moving")
			}
			if err = os.Rename(src, j.path(key)); err != nil {
				return err
			}
		}
	}
	if err := read(j.path("state.json"), &j.st); err != nil {
		return err
	}
	if e := flushTree(j.dir); e != nil {
		return e
	}
	j.movedFolders(j.st.Left)
	j.st.Before = nil
	j.st.DiskError = false
	if j.receiving && j.record().Step != "swapped" {
		if err = j.mark(restoreRecord{Move: true}, "swapped"); err != nil {
			return err
		}
	}
	j.tell()
	return nil
}
func (j *job) move(ctx context.Context, q request, s Site) (answer response, err error) {
	if s.Kind == "proxy" {
		return response{}, errors.New("publish the listening port on the new machine")
	}
	f, err := j.Newest(ctx)
	if err != nil {
		return response{}, err
	}
	var skipped []string
	defer func() {
		// Later passes can discover more unreadable files.
		if len(j.omit) > 0 {
			skipped = slices.AppendSeq(skipped, maps.Keys(j.omit))
			slices.Sort(skipped)
			skipped = slices.Compact(skipped)
		}
		if len(skipped) > 0 {
			answer.Text += "\nSkipped " + strings.Join(skipped, ", ")
		}
	}()
	dest := s
	if q.Spec != "" {
		var requested Site
		if e := settings.Decode(q.Spec, &requested); e != nil {
			return response{}, e
		}
		if e := dest.remap(requested.Data); e != nil {
			return response{}, e
		}
		dest.WaitFor = requested.WaitFor
	}
	dest.On = q.Dest
	if dest.Backup != nil && dest.Backup.To == dest.On {
		b := *dest.Backup
		b.To = s.On
		dest.Backup = &b
	}
	for _, v := range All(f) {
		if v.On == dest.On && v.Port == s.Port {
			dest.Port = freePort(f, dest.On)
		}
	}
	if err = validate(f, dest); err != nil {
		return response{}, err
	}
	if err = mounted(s); err != nil {
		return response{}, err
	}
	q.Spec = settings.Encode(dest)
	if containerized(s) {
		all := s
		all.Backup = nil
		inv, e := j.inventory(ctx, all)
		if e != nil {
			return response{}, e
		}
		skipped = inv.Skipped
		q.Space = map[string]int64{}
		for key, list := range inv.Folders {
			for _, v := range list {
				q.Space[key] += v.Space + 4096
			}
		}
	}
	q.Action = "preflight"
	preflight, err := send(ctx, j.Node, dest.On, q, nil)
	if err != nil {
		return response{}, err
	}
	var base snapshot
	if preflight.Base != nil {
		base = *preflight.Base
	}
	if base.ID != "" {
		defer func() { answer.Text += "\nResumed the previous transfer." }()
	}
	for attempt := 0; attempt < 3; attempt++ {
		var next snapshot
		next, err = j.prime(ctx, q, s, base)
		if err == nil {
			base = next
			break
		}
		if !containerized(s) || ctx.Err() != nil || attempt == 2 {
			break
		}
		// Recheck only after a broken transfer. Never stop the app on a stale inventory.
		retry, e := send(ctx, j.Node, dest.On, q, nil)
		if e != nil || retry.Base == nil {
			err = errors.Join(err, e)
			break
		}
		base = *retry.Base
	}
	if err != nil {
		return response{}, fmt.Errorf("first pass failed. The source is unchanged: %w", err)
	}
	ctx = context.WithoutCancel(ctx)
	q.Action = "move"
	if active(s) {
		s.Stopped = time.Now()
		if err = j.save(ctx, q, s); err != nil {
			return response{}, err
		}
		q.Base = settings.Encode(s)
		defer func() {
			if err == nil {
				return
			}
			clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.startupWait()+time.Minute)
			defer cancel()
			latest, e := j.Newest(clean)
			if e != nil || latest.Data["sites/"+s.Name+".yaml"] != q.Base {
				return
			}
			s.Stopped = time.Time{}
			q.Action = "start"
			if restart := j.deploy(clean, q, &s, nil); restart != nil {
				err = errors.Join(err, restart)
			} else {
				err = fmt.Errorf("move failed. The site is running again on %s: %w", j.Name, err)
			}
		}()
	}
	if err = j.stop(ctx); err != nil {
		return response{}, err
	}
	body, err := j.stream(context.WithValue(ctx, movePass{}, false), s, base, true)
	if err != nil {
		return response{}, err
	}
	defer body.Close()
	q.Action = "receive"
	ans, err := send(ctx, j.Node, dest.On, q, body)
	if err != nil {
		return response{}, fmt.Errorf("source kept. Check site show: %w", err)
	}
	j.forget()
	if err = j.leaveFolders(ctx, s); err != nil {
		return ans, err
	}
	if err = os.Remove(j.path("env")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return ans, err
	}
	// Retain the previous copy for recovery, outside the next site's folder.
	archive := j.Data("moved-sites", s.Name, ".lynk-before-"+time.Now().UTC().Format(stamp))
	if err = os.MkdirAll(filepath.Dir(archive), 0700); err != nil {
		return ans, err
	}
	if err = os.Rename(j.dir, archive); err != nil {
		return ans, err
	}
	return ans, nil
}

func (m *manager) backupDisk(dir string) error {
	var seen map[string]string
	m.mu.Lock()
	defer m.mu.Unlock()
	file := m.Data("backup-disks.json")
	seen = map[string]string{}
	if exists(file) {
		if err := read(file, &seen); err != nil {
			return err
		}
	}
	if prev := seen[dir]; prev != "" {
		return mounted(Site{WaitFor: []string{prev}})
	}
	mount := disk(dir)
	if mount == "" {
		mount = "/"
	}
	seen[dir] = mount
	return node.WriteJSON(file, seen)
}
