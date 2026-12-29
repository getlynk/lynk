package site

import (
	"archive/tar"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

// Each record is a complete tar member including its PAX headers. Reusing
// records preserves sparse extents and xattrs without requiring the backup
// machine to have the same user ids, OS or even Docker.
type entry struct {
	Path, Type, Mode, Owner, Time, Changed, Link, Group string
	Size, Space                                         int64
	Hash                                                string
	Content                                             string `json:",omitempty"`
	origin, rebuilt                                     string
	UserAttrs                                           string `json:",omitempty"`
	Linux                                               bool   `json:",omitempty"` // has Linux ACLs or extended attributes
}
type snapshot struct {
	Spec       string
	NeedsEnv   bool
	Skipped    []string `json:",omitempty"`
	Code       int
	SourceHash string `json:",omitempty"`
	Env        []byte // sealed, for when the machine is lost
	ID, Base   string
	Omitted    map[string][]string
	Targets    map[string]string
	Folders    map[string][]entry
	Docker     bool
}

func pipe(write func(io.Writer) error) io.ReadCloser {
	r, w := io.Pipe()
	go func() { w.CloseWithError(write(w)) }()
	return r
}
func sortEntries(list []entry) {
	slices.SortFunc(list, func(a, b entry) int {
		if a.Path == b.Path {
			return 0
		}
		if a.Path == "." {
			return -1
		}
		if b.Path == "." {
			return 1
		}
		return strings.Compare(a.Path, b.Path)
	})
	count := map[string]int{}
	for _, v := range list {
		count[v.Group]++
	}
	groups := map[string]string{}
	for i, v := range list {
		if count[v.Group] < 2 {
			list[i].Group = ""
			continue
		}
		if v.Group != "" {
			if groups[v.Group] == "" {
				groups[v.Group] = v.Path
			}
			list[i].Group = groups[v.Group]
		}
	}
}
func hostList(dir string) ([]entry, error) {
	var list []entry
	e := filepath.WalkDir(dir, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		a, e := d.Info()
		if e != nil {
			return e
		}
		name, _ := filepath.Rel(dir, path)
		st := a.Sys().(*syscall.Stat_t)
		v := entry{Path: name, Changed: fmt.Sprint(changeTime(st)), Mode: fmt.Sprintf("%o", a.Mode().Perm()), Owner: fmt.Sprintf("%d:%d", st.Uid, st.Gid), Time: fmt.Sprint(a.ModTime().UnixNano()), Type: "d"}
		if !a.IsDir() {
			if !a.Mode().IsRegular() {
				if a.Mode()&os.ModeSymlink != 0 {
					return errors.New("only regular files in static data")
				}
				v.Type = "special"
				list = append(list, v)
				return nil
			}
			v.Size = a.Size()
			v.Space = a.Size()
			v.Type = "f"
		}
		list = append(list, v)
		return nil
	})
	return list, e
}
func verifyList(want, got []entry) error {
	sortEntries(got)
	if len(want) != len(got) {
		return errors.New("restored file count differs from the backup")
	}
	for i, v := range want {
		a := got[i]
		if v.Path != a.Path || v.Type != a.Type || v.Size != a.Size || v.Mode != a.Mode || v.Owner != a.Owner || v.Link != a.Link || v.Group != a.Group || v.Time != a.Time || v.UserAttrs != a.UserAttrs {
			return fmt.Errorf("restored metadata differs at %s", v.Path)
		}
	}
	return nil
}
func (j *job) inventory(ctx context.Context, s Site) (snapshot, error) {
	snap := snapshot{Omitted: map[string][]string{}, Folders: map[string][]entry{}, Docker: containerized(s), Targets: map[string]string{}}
	for i, folder := range s.Data {
		if !folder.Read {
			snap.Targets[fmt.Sprintf("host%d", i)] = folder.Inside
		}
	}
	if err := mounted(s); err != nil {
		return snap, err
	}
	paths := j.folders(s, false)
	for key, path := range paths {
		if s.Backup != nil && (slices.Contains(s.Backup.Exclude, key) || slices.Contains(s.Backup.Exclude, path)) {
			snap.Omitted[key] = []string{"."}
			continue
		}
		if !exists(path) && key == "data" {
			continue
		}
		var list []entry
		var err error
		if snap.Docker {
			list, err = j.volumeList(ctx, path)
		} else {
			list, err = hostList(path)
		}
		if err != nil {
			return snap, err
		}
		list = slices.DeleteFunc(list, func(v entry) bool {
			if strings.HasPrefix(v.Path, ".lynk-before-") || strings.HasPrefix(v.Path, ".lynk-transfer-") {
				return true
			}
			for _, folder := range s.Data {
				if folder.Read && strings.HasPrefix(folder.Host, path+"/") {
					rel := strings.TrimPrefix(folder.Host, path+"/")
					if v.Path == rel || strings.HasPrefix(v.Path, rel+"/") {
						return true
					}
				}
			}
			for _, other := range paths {
				if strings.HasPrefix(other, path+"/") {
					rel := strings.TrimPrefix(other, path+"/")
					if v.Path == rel || strings.HasPrefix(v.Path, rel+"/") {
						return true
					}
				}
			}
			return false
		})
		if s.Backup != nil && s.Backup.Exclude != nil {
			list = slices.DeleteFunc(list, func(v entry) bool {
				if v.Path == "." {
					return false
				}
				for _, p := range s.Backup.Exclude {
					for _, name := range []string{filepath.Join(path, v.Path), filepath.Join(key, v.Path), v.Path} {
						if name == p {
							snap.Omitted[key] = append(snap.Omitted[key], v.Path)
						}
						if name == p || strings.HasPrefix(name, p+"/") {
							return true
						}
					}
				}
				return false
			})
		}
		if ctx.Value(warmKey{}) != nil {
			cutoff := float64(time.Now().Add(-time.Minute).Unix())
			list = slices.DeleteFunc(list, func(v entry) bool { ts, _ := strconv.ParseFloat(v.Changed, 64); return v.Type == "f" && ts > cutoff })
		}
		list = slices.DeleteFunc(list, func(v entry) bool {
			if j.omit[filepath.Join(path, v.Path)] || !slices.Contains([]string{"f", "d", "l"}, v.Type) {
				snap.Skipped = append(snap.Skipped, filepath.Join(path, v.Path))
				return true
			}
			return false
		})
		sortEntries(list)
		for _, v := range list {
			if !utf8.ValidString(v.Path + v.Link) {
				return snap, errors.New("data paths must be UTF-8")
			}
		}
		snap.Folders[key] = list
	}
	return snap, nil
}

func (s snapshot) delta(ctx context.Context, prev snapshot, receiving ...bool) map[string][]*entry {
	changed := map[string][]*entry{}
	for key, list := range s.Folders {
		old := make(map[string]*entry, len(prev.Folders[key]))
		if prev.Docker == s.Docker && prev.Targets[key] == s.Targets[key] {
			for i := range prev.Folders[key] {
				if ctx.Err() != nil {
					return nil
				}
				v := &prev.Folders[key][i]
				old[v.Path] = v
			}
		}
		bad := map[string]bool{}
		for i, v := range list {
			if ctx.Err() != nil {
				return nil
			}
			var before entry
			if p := old[v.Path]; p != nil {
				before = *p
			}
			if len(receiving) > 0 && v.Hash == "" {
				before = entry{}
			}
			hash, content, origin := before.Hash, before.Content, before.origin
			before.Hash = ""
			before.Content = ""
			before.origin = ""
			if v.Group != "" && v.Path != v.Group && old[v.Group] != nil && old[v.Group].Content != "" {
				before.Changed = v.Changed
			}
			if v.Content != "" && v.Content == content {
				before.Changed = v.Changed
			}
			v.Hash = ""
			v.Content = ""
			v.origin = ""
			list[i] = v
			if v.Changed == before.Changed {
				v.Linux = before.Linux
			}
			if v == before && hash != "" {
				list[i].Linux = v.Linux
				list[i].Hash = hash
				list[i].Content = content
				list[i].origin = origin
			} else if v.Group != "" {
				bad[v.Group] = true
			}
		}
		for i, v := range list {
			if v.Hash == "" || bad[v.Group] {
				list[i].Hash = ""
				list[i].Content = ""
				if len(receiving) == 0 {
					changed[key] = append(changed[key], &list[i])
				}
			}
		}
	}
	return changed
}
func (j *job) stream(ctx context.Context, s Site, prev snapshot, moving bool) (io.ReadCloser, error) {
	unreadable := func(path string, err error) error {
		p := node.Fix("site_disk", fmt.Sprintf("cannot read %s. Use --skip-damaged to omit unreadable files: %v", path, err), "lynk site show "+s.Name, false)
		p.Err = err
		return p
	}
	if moving {
		s.Backup = nil
	}
	snap, err := j.inventory(ctx, s)
	if err != nil {
		return nil, err
	}
	if ctx.Value(warmKey{}) == nil {
		j.st.DataSize = 0
		for _, list := range snap.Folders {
			for _, v := range list {
				j.st.DataSize += v.Size
			}
		}
	}
	if !moving && ctx.Value(warmKey{}) == nil && s.Version > 0 && exists(j.version(s.Version)) {
		snap.Code = s.Version
		snap.Spec = settings.Encode(s)
		snap.NeedsEnv = len(fileBytes(j.path("env"))) > 0
	}
	if b := fileBytes(j.path("env")); !moving && len(b) > 0 && j.Vault != "" {
		if snap.Env, err = j.Seal(b); err != nil {
			return nil, err
		}
	}
	if err = j.compareContents(ctx, s, snap, prev); err != nil {
		return nil, err
	}
	snap.Base = prev.ID
	changed := snap.delta(ctx, prev)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return pipe(func(w io.Writer) error {
		if e := json.NewEncoder(w).Encode(snap); e != nil {
			return e
		}
		for _, key := range slices.Sorted(maps.Keys(changed)) {
			path := j.folders(s, false)[key]
			if snap.Docker {
				if e := j.volumePack(ctx, path, changed[key], w); e != nil {
					return unreadable(path, e)
				}
			} else {
				tw := tar.NewWriter(w)
				for _, v := range changed[key] {
					if e := add(tw, path, v.Path, v.Path); e != nil {
						return unreadable(filepath.Join(path, v.Path), e)
					}
				}
				if e := tw.Close(); e != nil {
					return e
				}
			}
		}
		if snap.Code > 0 {
			tw := tar.NewWriter(w)
			if err := tree(tw, j.version(s.Version), "."); err != nil {
				return err
			}
			return tw.Close()
		}
		if moving {
			tw := tar.NewWriter(w)
			first, twoPass := ctx.Value(movePass{}).(bool)
			for _, key := range []string{"versions", "state.json", "env"} {
				if twoPass && first != (key == "versions") {
					continue
				}
				if !exists(j.path(key)) {
					continue
				}
				if key == "versions" {
					if e := tree(tw, j.path(key), key); e != nil {
						return e
					}
				} else if e := add(tw, j.dir, key, key); e != nil {
					return e
				}
			}
			if e := tw.Close(); e != nil {
				return e
			}
		}
		return mounted(s)
	}), nil
}

func recordPath(dir, key, path string) string {
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(key+"\x00"+path)))
	return filepath.Join(dir, "records", id[:2], id[2:])
}

func writeRecords(w io.Writer, dir string, list []entry) error {
	for _, v := range list {
		if v.rebuilt != "" {
			if _, e := io.WriteString(w, v.rebuilt); e != nil {
				return e
			}
			continue
		}
		f, e := os.Open(recordPath(dir, "", v.Path))
		if e != nil {
			return e
		}
		h := sha256.New()
		_, e = io.Copy(io.MultiWriter(w, h), f)
		f.Close()
		if e != nil {
			return e
		}
		if fmt.Sprintf("%x", h.Sum(nil)) != v.Hash {
			return fmt.Errorf("damaged backup record %s", v.Path)
		}
	}
	_, e := w.Write(make([]byte, 1024))
	return e
}

func receiveRecord(r io.Reader, path string, v *entry) error {
	f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	e = copyRecord(r, f, v)
	return errors.Join(e, f.Close())
}

type counted struct {
	io.Writer
	n int64
}

func (c *counted) Write(p []byte) (int, error) {
	n, e := c.Writer.Write(p)
	c.n += int64(n)
	return n, e
}
func copyRecord(r io.Reader, w io.Writer, v *entry) error {
	h := sha256.New()
	c := &counted{Writer: io.MultiWriter(w, h)}
	raw := io.TeeReader(r, c)
	tr := tar.NewReader(raw)
	header, e := tr.Next()
	if e != nil {
		return fmt.Errorf("incomplete backup record: %w", e)
	}
	if filepath.Clean(header.Name) != v.Path || !filepath.IsLocal(header.Name) {
		return errors.New("unexpected backup path")
	}
	if v.Time != "" {
		at := fmt.Sprint(header.ModTime.UnixNano())
		mode := header.Mode & 0777
		if strings.Contains(v.Time, ".") {
			at = fmt.Sprintf("%d.%09d0", header.ModTime.Unix(), header.ModTime.Nanosecond())
			mode = header.Mode & 07777
		}
		if at != v.Time || fmt.Sprintf("%o", mode) != v.Mode || fmt.Sprintf("%d:%d", header.Uid, header.Gid) != v.Owner {
			return fmt.Errorf("metadata changed during backup: %s", v.Path)
		}
	}
	for k := range header.PAXRecords {
		if strings.HasPrefix(k, "SCHILY.acl.") || strings.HasPrefix(k, "SCHILY.xattr.") {
			v.Linux = true
		}
	}
	switch header.Typeflag {
	case tar.TypeReg:
		if v.Type != "f" || header.Size != v.Size {
			return errors.New("file size changed during backup")
		}
	case tar.TypeDir:
		if v.Type != "d" {
			return errors.New("unexpected directory")
		}
	case tar.TypeSymlink:
		if v.Type != "l" || v.Link != header.Linkname {
			return errors.New("link changed during backup")
		}
	case tar.TypeLink:
		if v.Group == "" || v.Group != filepath.Clean(header.Linkname) {
			return errors.New("hard link changed during backup")
		}
	default:
		return errors.New("unsupported backup record")
	}
	content := sha256.New()
	if _, e = io.Copy(content, tr); e != nil {
		return e
	}
	at := c.n
	if _, e = io.CopyN(io.Discard, raw, (512-at%512)%512); e != nil {
		return e
	}
	sum := fmt.Sprintf("%x", h.Sum(nil))
	if v.Hash != "" && v.Hash != sum {
		return fmt.Errorf("backup checksum failed for %s", v.Path)
	}
	if header.Typeflag == tar.TypeReg {
		v.Content = fmt.Sprintf("%x", content.Sum(nil))
	}
	v.Hash = sum
	return nil
}

func availableSpace(path string, need int64) error {
	var stat syscall.Statfs_t
	if e := syscall.Statfs(path, &stat); e != nil {
		return e
	}
	if need < 0 || int64(stat.Bavail)*int64(stat.Bsize) < need {
		return fmt.Errorf("not enough free space. Need %d bytes", need)
	}
	return nil
}
func receiveSnapshot(r io.Reader, dir, previous string, prev snapshot, restore, moving bool, stages ...*staging) (snapshot, error) {
	ctx := context.Background()
	if tr, ok := r.(*transferReader); ok {
		ctx = tr.ctx
	}
	br := bufio.NewReader(r)
	var snap snapshot
	line, e := br.ReadBytes('\n')
	if e != nil {
		return snap, e
	}
	if e = json.Unmarshal(line, &snap); e != nil {
		return snap, errors.New("cannot read backup manifest")
	}
	if !restore {
		if snap.Base != prev.ID {
			return snap, errors.New("backup changed. Retry")
		}
		snap.delta(ctx, prev, true)
		if ctx.Err() != nil {
			return snap, ctx.Err()
		}
	}
	var progress *meter
	if tr, ok := r.(*transferReader); ok {
		progress = tr.j.measure(tr.action, snap)
		progress.p.Resumed = strings.HasPrefix(snap.Base, ".resume-") || strings.HasPrefix(snap.Base, ".lynk-before-")
		defer progress.finish()
		if len(stages) > 0 {
			stages[0].progress = progress
		}
	}
	need := int64(len(line)) * 2
	for key, list := range snap.Folders {
		if !serviceName.MatchString(key) || len(list) == 0 || list[0].Path != "." || list[0].Type != "d" {
			return snap, errors.New("invalid folder")
		}
		for _, v := range list {
			if !filepath.IsLocal(v.Path) || filepath.Clean(v.Path) != v.Path || v.Space < 0 {
				return snap, errors.New("invalid data path")
			}
			if len(stages) == 0 && (restore || v.Hash == "") {
				need += v.Space + 8192
			}
		}
	}
	if e = availableSpace(dir, need); e != nil {
		return snap, e
	}
	if moving && len(stages) > 0 && stages[0].receiving {
		if e = stages[0].checkpoint(snap); e != nil {
			return snap, e
		}
	}
	var journal *os.File
	if !moving && !restore {
		if e = node.WriteJSON(filepath.Join(dir, "pending.json"), snap); e != nil {
			return snap, e
		}
		journal, e = os.Create(filepath.Join(dir, "done"))
		if e != nil {
			return snap, e
		}
		defer journal.Close()
	}
	for _, key := range slices.Sorted(maps.Keys(snap.Folders)) {
		list := snap.Folders[key]
		sent := false
		if len(stages) > 0 {
			if !snap.Docker {
				return snap, errors.New("expected container data")
			}
			if err := stages[0].stage(br, key, list); err != nil {
				return snap, err
			}
			sent = true
		} else {
			for i, v := range list {
				if ctx.Err() != nil {
					return snap, ctx.Err()
				}
				path := recordPath(filepath.Join(dir, key), "", v.Path)
				if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
					return snap, e
				}
				if !restore && v.Hash != "" {
					base := previous
					if v.origin != "" {
						base = v.origin
					}
					e = os.Link(recordPath(filepath.Join(base, key), "", v.Path), path)
					progress.advance(v)
				} else {
					sent = true
					e = progress.track(br, v, func(input io.Reader) error { return receiveRecord(input, path, &list[i]) })
					if e != nil && restore {
						return snap, fmt.Errorf("damaged record %s/%s. Use --skip-damaged for the rest: %w", key, v.Path, e)
					}
				}
				if e == nil && journal != nil {
					_, e = fmt.Fprintln(journal, list[i].Hash, list[i].Content)
				}
				if e != nil {
					return snap, e
				}
			}
		}
		if sent {
			end := make([]byte, 1024)
			if _, e = io.ReadFull(br, end); e != nil || !allZero(end) {
				return snap, errors.New("incomplete backup stream")
			}
		}
	}
	if !restore && !moving && snap.Code > 0 {
		code := filepath.Join(dir, "code")
		if e = extract(br, code, true); e == nil {
			h := sha256.New()
			tw := tar.NewWriter(checkedWriter{ctx, h})
			if e = errors.Join(tree(tw, code, ".", true), tw.Close()); e == nil {
				snap.SourceHash = fmt.Sprintf("%x", h.Sum(nil))
			}
		}
	} else if moving {
		e = extract(br, filepath.Join(dir, "site"), true)
	} else if _, e = br.ReadByte(); e == io.EOF {
		e = nil
	} else {
		e = errors.New("incomplete backup transfer")
	}
	if e != nil {
		return snap, e
	}
	if ctx.Err() != nil {
		return snap, ctx.Err()
	}
	if journal != nil {
		if e = journal.Sync(); e != nil {
			return snap, e
		}
	}
	if ctx.Err() != nil {
		return snap, ctx.Err()
	}
	if e = writeManifest(dir, snap); e == nil && journal != nil {
		os.Remove(filepath.Join(dir, "pending.json"))
		os.Remove(filepath.Join(dir, "done"))
	}
	return snap, e
}
func allZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

func (s snapshot) skipped(key string) bool {
	return slices.Equal(s.Omitted[key], []string{"."})
}
func (j *job) applySnapshot(ctx context.Context, s Site, dir string, snap snapshot, moving bool) error {
	if snap.Docker != containerized(s) {
		return errors.New("backup kind does not match this site")
	}
	if e := mounted(s); e != nil {
		return e
	}
	for i, folder := range s.Data {
		if !folder.Read && snap.Targets[fmt.Sprintf("host%d", i)] != folder.Inside {
			return errors.New("backup folder layout differs. Check site data paths")
		}
	}
	paths := j.folders(s, false)
	for k := range paths {
		if k != "data" && len(snap.Folders[k]) == 0 && !snap.skipped(k) {
			return errors.New("missing backup folder " + k)
		}
	}
	for k := range snap.Folders {
		if paths[k] == "" {
			return errors.New("unexpected backup folder " + k)
		}
	}
	if !moving {
		if e := j.stop(ctx); e != nil {
			return e
		}
	}
	for key, list := range snap.Folders {
		store := filepath.Join(dir, key)
		dest := paths[key]
		if snap.Docker {
			return errors.New("container restore requires staging")
		} else {
			if e := j.restoreFiles(dest, store, list, moving); e != nil {
				return e
			}
		}
	}
	return nil
}
func (j *job) restoreFiles(dest, store string, list []entry, moving bool) error {
	if e := os.MkdirAll(filepath.Dir(dest), 0700); e != nil {
		return e
	}
	stage, e := os.MkdirTemp(filepath.Dir(dest), ".restore-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(stage)
	body := pipe(func(w io.Writer) error { return writeRecords(w, store, list) })
	defer body.Close()
	if e = extract(body, stage, true); e != nil {
		return e
	}
	for _, v := range slices.Backward(list) {
		mode, e := strconv.ParseUint(v.Mode, 8, 32)
		if e != nil {
			return e
		}
		path := filepath.Join(stage, v.Path)
		if e = os.Chmod(path, os.FileMode(mode)); e != nil {
			return e
		}
		ns, e := strconv.ParseInt(v.Time, 10, 64)
		if e != nil {
			return e
		}
		at := time.Unix(0, ns)
		if e = os.Chtimes(path, at, at); e != nil {
			return e
		}
	}
	got, e := hostList(stage)
	if e != nil {
		return e
	}
	if e = verifyList(list, got); e != nil {
		return e
	}
	if e = flushTree(stage); e != nil {
		return e
	}
	stageName := ".lynk-before-" + time.Now().UTC().Format(stamp)
	if !exists(dest) {
		if e = os.Rename(stage, dest); e != nil {
			return e
		}
		return syncDir(filepath.Dir(dest))
	}
	if moving {
		return errors.New("move destination is occupied")
	}
	if dest != j.path("data") {
		return errors.New("static sites require managed data")
	}
	rec := restoreRecord{Static: true, Stage: stageName, Folders: []string{j.dir}}
	if e = os.Mkdir(j.path(stageName), 0700); e != nil {
		return e
	}
	if e = j.mark(rec, "swapping"); e != nil {
		return e
	}
	if e = os.Rename(dest, j.path(stageName, "old")); e == nil {
		e = os.Rename(stage, dest)
	}
	if e != nil {
		return errors.Join(e, j.undoRestore(context.Background(), Site{}))
	}
	return j.mark(rec, "swapped")
}

// Each complete record gets a line, in the same order as the manifest.
// Never reuse the record in flight when either end disappeared.
func resumed(dir string) (snapshot, bool) { return resumedContext(context.Background(), dir) }
func resumedContext(ctx context.Context, dir string) (snapshot, bool) {
	var s snapshot
	if read(filepath.Join(dir, "pending.json"), &s) != nil {
		// The peer can disappear between closing the manifest and flushing it.
		if strings.HasPrefix(filepath.Base(dir), ".resume-") && readManifest(dir, &s) == nil {
			s.ID = filepath.Base(dir)
			return s, true
		}
		return s, false
	}
	f, e := os.Open(filepath.Join(dir, "done"))
	if e != nil {
		return s, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	n := 0
	for _, key := range slices.Sorted(maps.Keys(s.Folders)) {
		list := s.Folders[key]
		for i := range list {
			if ctx.Err() != nil {
				return s, false
			}
			if !sc.Scan() || len(sc.Text()) < 65 {
				list = list[:i]
				break
			}
			list[i].Hash = sc.Text()[:64]
			list[i].Content = sc.Text()[65:]
			n++
		}
		if len(list) == 0 {
			delete(s.Folders, key)
		} else {
			s.Folders[key] = list
		}
	}
	s.ID = filepath.Base(dir)
	return s, n > 0
}
