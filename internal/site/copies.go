package site

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

type savedCopy struct {
	Machine string    `json:"machine"`
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	At      time.Time `json:"at"`
	Why     string    `json:"why"`
	Mount   string    `json:"mount,omitempty"`
}

// Folder identities and a digest of the stopped tree distinguish returning
// to a site's own files from overwriting somebody else's directory.
type originalData struct {
	Folders []Folder
	Trees   map[string]string
	Managed string
}

func (j *job) originalPath() string { return j.Data("lost-sites", j.name+".json") }
func (j *job) fingerprint(ctx context.Context, path string) string {
	list, err := j.volumeList(ctx, path)
	if err != nil {
		return ""
	}
	sortEntries(list)
	h := sha256.New()
	fmt.Fprintln(h, fileID(path))
	for _, v := range list {
		if v.Path == "." || strings.HasPrefix(v.Path, ".lynk-before-") || strings.HasPrefix(v.Path, ".lynk-transfer-") {
			continue
		}
		// A same-size rewrite can preserve mtime, but changes ctime.
		fmt.Fprintf(h, "%q %q %q %q %d %s %s %q\n", v.Path, v.Type, v.Mode, v.Owner, v.Size, v.Time, v.Changed, v.Link)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}
func (j *job) leaveFolders(ctx context.Context, s Site) error {
	original := originalData{Folders: s.Data, Trees: map[string]string{}}
	for _, v := range s.Data {
		if !v.Read {
			original.Trees[v.Host] = j.fingerprint(ctx, v.Host)
		}
	}
	return node.WriteJSON(j.originalPath(), original)
}
func (j *job) returning(ctx context.Context, path string) bool {
	var original originalData
	if read(j.originalPath(), &original) != nil {
		return false
	}
	return original.Trees[path] != "" && original.Trees[path] == j.fingerprint(ctx, path)
}

func (j *job) indexPath() string { return j.Data("site-copies", j.name+".json") }
func (j *job) readIndex(index *map[string]savedCopy) error {
	if e := read(j.indexPath(), index); e == nil || os.IsNotExist(e) {
		return nil
	}
	*index = nil
	return os.Rename(j.indexPath(), j.indexPath()+"-unreadable-"+time.Now().UTC().Format(stamp))
}
func (j *job) remember(rec restoreRecord) error {
	if len(rec.Folders) == 0 {
		return nil
	}
	var index map[string]savedCopy
	if e := j.readIndex(&index); e != nil {
		return e
	}
	if index == nil {
		index = map[string]savedCopy{}
	}
	for _, dir := range rec.Folders {
		path := filepath.Join(dir, rec.Stage)
		why := "restore"
		if rec.Step == "download" {
			why = "download"
		}
		if rec.Move {
			why = "move"
			if rec.Step == "staged" {
				why = "upload"
			}
		}
		at, e := copyDate(path)
		if e != nil {
			return e
		}
		index[path] = savedCopy{Machine: j.Name, Path: path, At: at, Why: why, Mount: disk(dir), Size: -1}
	}
	return node.WriteJSON(j.indexPath(), index)
}
func copyDate(p string) (time.Time, error) {
	d, ok := strings.CutPrefix(filepath.Base(p), ".lynk-before-")
	if !ok {
		return time.Time{}, errors.New("invalid saved folder")
	}
	return time.Parse(stamp, d)
}
func (j *job) saved(ctx context.Context, measure bool) ([]savedCopy, error) {
	if measure {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
	}
	var index map[string]savedCopy
	if e := j.readIndex(&index); e != nil {
		return nil, e
	}
	if index == nil {
		index = map[string]savedCopy{}
	}
	add := func(p, why string) {
		at, e := copyDate(p)
		if e != nil {
			return
		}
		if _, ok := index[p]; !ok {
			index[p] = savedCopy{Machine: j.Name, Path: p, Why: why, At: at, Size: -1}
		}
	}
	for _, p := range j.st.Before {
		if filepath.Dir(p) == j.dir || filepath.Dir(p) == j.path("data") {
			add(p, "restore")
		}
	}
	for _, kind := range []string{"moved-sites", "failed-moves"} {
		root := j.Data(kind, j.name)
		dirs, e := os.ReadDir(root)
		if e != nil && !os.IsNotExist(e) {
			return nil, e
		}
		for _, d := range dirs {
			if d.IsDir() {
				add(filepath.Join(root, d.Name()), kind)
			}
		}
	}
	var out []savedCopy
	if measure {
		var lost originalData
		if s, _ := Get(j.Settings(), j.name); s.On != j.Name && read(j.originalPath(), &lost) == nil {
			if lost.Managed != "" && exists(lost.Managed) {
				out = append(out, savedCopy{Machine: j.Name, Path: lost.Managed, Why: "original data (kept)", Size: -1})
			}
			for _, d := range lost.Folders {
				out = append(out, savedCopy{Machine: j.Name, Path: d.Host, Why: "original data (kept)", Size: -1})
			}
		}
	}
	for p, v := range index {
		if _, e := copyDate(p); e != nil || !filepath.IsAbs(p) || p != v.Path {
			return nil, errors.New("invalid saved folder")
		}
		if v.Mount != "" && !isMount(v.Mount) {
			out = append(out, v)
			continue
		}
		st, e := os.Lstat(p)
		if os.IsNotExist(e) {
			delete(index, p)
			continue
		}
		if e != nil && !os.IsPermission(e) {
			return nil, e
		}
		if e == nil && !st.IsDir() {
			return nil, fmt.Errorf("saved folder changed: %s", p)
		}
		if measure && v.Size < 0 {
			size, err := treeBytes(ctx, p)
			if err != nil && ctx.Err() == nil {
				size, err = j.volumeSize(ctx, p)
			}
			if err == nil {
				v.Size = size
				index[p] = v
			}
		}
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b savedCopy) int { return b.At.Compare(a.At) })
	if measure && len(index) > 0 {
		if e := node.WriteJSON(j.indexPath(), index); e != nil {
			return nil, e
		}
	}
	return out, nil
}
func treeBytes(ctx context.Context, root string) (int64, error) {
	var size int64
	e := filepath.WalkDir(root, func(_ string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.Type().IsRegular() {
			st, e := d.Info()
			if e != nil {
				return e
			}
			size += st.Size()
		}
		return nil
	})
	return size, e
}
func (j *job) cleanSaved(ctx context.Context) error {
	list, e := j.saved(ctx, false)
	if e != nil {
		return e
	}
	f, e := j.Newest(ctx)
	if e != nil {
		return e
	}
	var missing error
	for _, v := range list {
		if v.Mount != "" && !isMount(v.Mount) {
			missing = fmt.Errorf("mount %s to clean the remaining copies", v.Mount)
			continue
		}
		if e = separate(f, j.Name, j.name, filepath.Dir(v.Path)); e != nil {
			return e
		}
		if v.Why == "failed-moves" || v.Why == "moved-sites" {
			e = j.discard(context.WithoutCancel(ctx), v.Path)
		} else {
			_, e = os.Lstat(v.Path)
			if !os.IsPermission(e) {
				e = os.RemoveAll(v.Path)
			}
			if e != nil {
				prepareDelete(v.Path)
				e = j.volume(context.WithoutCancel(ctx), filepath.Dir(v.Path), true, nil, nil, `test -x .; rm -rf -- "$1"; test ! -e "$1"`, "clean", filepath.Base(v.Path))
			}
		}
		if e != nil {
			return fmt.Errorf("could not remove %s: %w", v.Path, e)
		}
	}
	if missing != nil {
		return missing
	}
	if e = os.Remove(j.indexPath()); e != nil && !os.IsNotExist(e) {
		return e
	}
	os.RemoveAll(j.moveCache())
	j.st.Before = nil
	if exists(j.path("state.json")) {
		j.tell()
	}
	return nil
}
func showCopies(c *cli.Ctx, f settings.Files, name string) (int, *Progress) {
	// A missing machine must not use up the time for all the others.
	ctx, cancel := context.WithTimeout(c, 10*time.Second)
	defer cancel()
	names := f.Names("machines")
	results := make([]response, len(names))
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, on := range names {
		wg.Go(func() { results[i], errs[i] = send(ctx, c.Node, on, request{Name: name, Action: "copies"}, nil) })
	}
	wg.Wait()
	all := []savedCopy{}
	var progress *Progress
	for i, on := range names {
		if errs[i] != nil {
			c.Note("Cannot list saved copies on %s. %v", on, errs[i])
			continue
		}
		ans := results[i]
		if ans.State.Progress != nil {
			progress = ans.State.Progress
		}
		for _, v := range ans.Copies {
			size := "size unknown"
			if v.Size >= 0 {
				size = fmt.Sprintf("%d bytes", v.Size)
			}
			date := ""
			if !v.At.IsZero() {
				date = v.At.Format(time.RFC3339)
			}
			c.Say("Saved on %s  %s  %s  %s  %s", on, v.Path, size, date, v.Why)
		}
		all = append(all, ans.Copies...)
	}
	c.Set("copies", all)
	return len(all), progress
}
func (j *job) quarantine() error {
	if !exists(j.path(journal)) {
		return nil
	}
	var rec restoreRecord
	if read(j.path(journal), &rec) == nil && slices.Contains([]string{"staged", "swapping", "swapped", "live"}, rec.Step) {
		return nil
	}
	if err := node.WriteFile(j.path("check-data"), nil); err != nil {
		return err
	}
	path := j.path("unreadable-" + time.Now().UTC().Format(stamp) + ".json")
	if err := os.Rename(j.path(journal), path); err != nil {
		return err
	}
	err := fmt.Errorf("unreadable journal saved at %s. Data left in place. Check it before starting", path)
	j.st.Text = err.Error() + ". Backups are paused until site start or restore succeeds"
	j.st.State = "waiting"
	j.tell()
	j.report(context.Background(), "journal", err)
	return err
}
func (j *job) archive(kind string) error {
	path := j.Data(kind, j.name, ".lynk-before-"+time.Now().UTC().Format(stamp))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err := os.Rename(j.dir, path); err != nil {
		return err
	}
	j.forget()
	j.st = State{}
	return nil
}
