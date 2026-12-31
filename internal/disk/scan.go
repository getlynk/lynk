package disk

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
)

type mount struct {
	path, kind string
	slow       bool
}

func (m mount) local() bool {
	return slices.Contains(strings.Fields("ext4 xfs btrfs zfs tmpfs apfs hfs"), m.kind)
}
func mountFor(ms []mount, p string) mount {
	var best mount
	for _, m := range ms {
		if within(p, m.path) && len(m.path) >= len(best.path) {
			best = m
		}
	}
	return best
}

type inode struct{ dev, ino uint64 }

func key(st os.FileInfo) inode    { s := st.Sys().(*syscall.Stat_t); return inode{uint64(s.Dev), s.Ino} }
func blocks(st os.FileInfo) int64 { return st.Sys().(*syscall.Stat_t).Blocks * 512 }

type counter map[inode]bool

func (seen counter) add(c *Category, st os.FileInfo) {
	id := key(st)
	links := st.Sys().(*syscall.Stat_t).Nlink
	if !st.IsDir() && links > 1 {
		if seen[id] {
			return
		}
		seen[id] = true
	}
	b := blocks(st)
	c.Bytes += b
	c.UpTo += b
	c.Apparent += st.Size()
	if (st.IsDir() || links == 1) && runtime.GOOS != "darwin" {
		c.AtLeast += b
	}
}
func bucket(home, p string) string {
	switch {
	case within(p, "/var/lib/docker"), within(p, filepath.Join(home, ".local/share/docker")), strings.HasSuffix(p, "/Docker.raw"), strings.HasSuffix(p, "/data.img"):
		return "docker"
	case within(p, home):
		rel, _ := filepath.Rel(home, p)
		for _, pair := range [][2]string{{".t3/worktrees", "worktrees"}, {".t3", "t3"}, {"Library/Developer/Xcode", "xcode"}, {"Library/Developer/CoreSimulator", "simulators"}, {".cache/go-build", "go"}, {"Library/Caches/go-build", "go"}, {".gradle", "gradle"}, {".npm", "npm"}, {"code", "projects"}, {".cache", "caches"}, {"Library/Caches", "caches"}, {".local/share/lynk", "lynk"}} {
			if within(rel, pair[0]) {
				return pair[1]
			}
		}
		return "personal"
	case within(p, "/tmp"), within(p, "/private/tmp"):
		return "temporary"
	case within(p, "/home"), within(p, "/Users"):
		return "other users"
	case within(p, "/var/log"):
		return "logs"
	}
	return "system and data"
}
func inventory(n *node.Node, ms []mount) []DiskInfo {
	m := n.Me()
	paths := append([]string{n.Home, "/tmp"}, machine.OtherDisks(n.Home)...)
	paths = append(paths, config(m).Mounts...)
	var out []DiskInfo
	seen := map[uint64]bool{}
	for i, path := range paths {
		if !filepath.IsAbs(path) {
			continue
		}
		mt := mountFor(ms, path)
		if i > 0 && (!mt.local() || i == 1 && mt.kind != "tmpfs") {
			continue
		}
		st, e := os.Stat(path)
		if e != nil || seen[key(st).dev] {
			continue
		}
		seen[key(st).dev] = true
		kind := "data"
		if i == 0 {
			kind = "home"
		} else if i == 1 {
			kind = "tmpfs"
		}
		total, free := machine.Space(path)
		d := DiskInfo{Mount: mt.path, Total: total, Free: free, Reserved: machine.Reserved(path), Level: Policy(m, total, free, kind).Level}
		if runtime.GOOS == "darwin" && i == 0 && sameDevice(path, "/System/Volumes/Data") {
			d.Mount = "/System/Volumes/Data"
		}
		if d.Mount == "" || !sameDevice(path, d.Mount) {
			d.Mount = path
		}
		d.Used = max(0, total-free-d.Reserved)
		d.Unseen = d.Used
		out = append(out, d)
	}
	return out
}

var readDir = os.ReadDir
var scanTimeout = 10 * time.Minute
var scanBusy atomic.Bool

func stripDataVolume(p string) string {
	p = filepath.Clean(p)
	if p == "/System/Volumes/Data" {
		return "/"
	}
	if rest, ok := strings.CutPrefix(p, "/System/Volumes/Data/"); ok {
		return "/" + rest
	}
	return p
}

// darwinProtected lists paths that can trigger macOS permission prompts or hang on removable/network mounts.
func darwinProtected(home, p string) bool {
	p = stripDataVolume(p)
	home = stripDataVolume(home)
	for _, root := range []string{"/Volumes", "/Network", "/System", "/dev", "/cores", "/.Spotlight-V100", "/.fseventsd", "/.Trashes", "/.DocumentRevisions-V100", "/.TemporaryItems", "/.vol", "/private/var/db", "/private/var/protected", "/private/var/root", "/private/var/audit", "/private/var/backups"} {
		if within(p, root) {
			return true
		}
	}
	if rest, ok := strings.CutPrefix(p, "/private/var/folders"); ok {
		// Builds and tests leave their files in xx/yyy/T, the temporary folder of an account. The rest belongs to apps.
		parts := strings.Split(rest, "/")
		if len(parts) < 5 || parts[3] != "T" || strings.HasPrefix(parts[4], "com.apple.") {
			return true
		}
	}
	if strings.HasPrefix(p, "/Library/") && !within(p, "/Library/Developer") && !within(p, "/Library/Caches") {
		return true
	}
	if home == "" || home == "/" || !strings.HasPrefix(p, home+"/") {
		return false
	}
	rel := strings.TrimPrefix(p, home+"/")
	for _, name := range []string{"Desktop", "Documents", "Downloads", "Movies", "Music", "Pictures", ".Trash"} {
		if within(rel, name) {
			return true
		}
	}
	libRel, ok := strings.CutPrefix(rel, "Library/")
	if !ok {
		return false
	}
	for _, allowed := range []string{"Developer", "Android", "pnpm"} {
		if within(libRel, allowed) {
			return false
		}
	}
	if libRel == "Caches" {
		return false
	}
	if rest, ok := strings.CutPrefix(libRel, "Caches/"); ok {
		seg, _, _ := strings.Cut(rest, "/")
		if strings.HasPrefix(seg, "com.apple.") || slices.Contains([]string{"CloudKit", "FamilyCircle", "GeoServices", "PassKit", "SiriTTS"}, seg) {
			return true
		}
		return false
	}
	return true
}

func walkTree(root string, fn fs.WalkDirFunc) error {
	st, e := os.Lstat(root)
	if e != nil {
		return fn(root, nil, e)
	}
	return walkEntry(root, fs.FileInfoToDirEntry(st), fn)
}

func walkEntry(p string, d fs.DirEntry, fn fs.WalkDirFunc) error {
	if e := fn(p, d, nil); e != nil {
		if d.IsDir() && errors.Is(e, filepath.SkipDir) {
			return nil
		}
		return e
	}
	if !d.IsDir() {
		return nil
	}
	entries, e := readDir(p)
	if e != nil {
		if err := fn(p, d, e); err != nil && !errors.Is(err, filepath.SkipDir) {
			return err
		}
		return nil
	}
	for _, entry := range entries {
		if e := walkEntry(filepath.Join(p, entry.Name()), entry, fn); e != nil {
			if errors.Is(e, filepath.SkipDir) {
				return nil
			}
			return e
		}
	}
	return nil
}

func markPartial(ds []DiskInfo, note string) []DiskInfo {
	for i := range ds {
		ds[i].Partial = true
		ds[i].Notes = append(ds[i].Notes, note)
	}
	return ds
}

func Scan(ctx context.Context, n *node.Node) []DiskInfo {
	ds := inventory(n, mounts())
	if !scanBusy.CompareAndSwap(false, true) {
		return markPartial(ds, "Previous scan is still blocked")
	}
	scanCtx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	done := make(chan []DiskInfo, 1)
	go func() {
		defer scanBusy.Store(false)
		done <- scanAll(scanCtx, n)
	}()
	select {
	case out := <-done:
		return out
	case <-scanCtx.Done():
		return markPartial(ds, "Scan timed out")
	}
}

func scanAll(ctx context.Context, n *node.Node) []DiskInfo {
	ms := mounts()
	ds := inventory(n, ms)
	for i := range ds {
		d := &ds[i]
		mt := mountFor(ms, d.Mount)
		if (i > 0 && mt.kind != "tmpfs") || !mt.local() || mt.slow || frozen(config(n.Me()).Freeze, time.Now()) || ctx.Err() != nil {
			d.Partial = true
			d.Notes = append(d.Notes, "Only free space checked")
			continue
		}
		root, e := os.Stat(d.Mount)
		if e != nil {
			d.Partial = true
			continue
		}
		dev := key(root).dev
		home := n.Home
		if d.Mount == "/System/Volumes/Data" {
			home = filepath.Join(d.Mount, n.Home)
		}
		seen := counter{}
		cats := map[string]*Category{}
		skip := map[string]bool{}
		for _, m := range ms {
			if m.path != d.Mount {
				skip[m.path] = true
			}
		}
		var kept, unreadable bool
		freeze := config(n.Me()).Freeze
		checkAt := time.Now().Add(time.Second)
		keep := n.Me().Keep
		err := walkTree(d.Mount, func(p string, entry os.DirEntry, e error) error {
			if len(freeze) > 0 && time.Now().After(checkAt) {
				if frozen(freeze, time.Now()) {
					return context.Canceled
				}
				checkAt = time.Now().Add(time.Second)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if e != nil {
				unreadable = true
				return nil
			}
			if skip[p] || (filepath.Dir(p) == "/home" || filepath.Dir(p) == "/Users" || filepath.Dir(p) == "/System/Volumes/Data/Users") && !within(home, p) {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if runtime.GOOS == "darwin" && darwinProtected(home, p) {
				unreadable = true
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			for _, k := range keep {
				if strings.Contains(k, "/") && within(p, keepPath(home, k)) || strings.HasPrefix(p, "/System/Volumes/Data/") && strings.Contains(k, "/") && within(strings.TrimPrefix(p, "/System/Volumes/Data"), keepPath(n.Home, k)) {
					kept = true
					if entry.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
			}
			st, e := entry.Info()
			if e != nil || key(st).dev != dev {
				unreadable = true
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			name := bucket(home, p)
			if cats[name] == nil {
				cats[name] = &Category{Name: name}
			}
			seen.add(cats[name], st)
			return nil
		})
		if err != nil {
			d.Partial = true
		}
		if unreadable {
			d.Notes = append(d.Notes, "Unreadable files are included in the remaining space")
		}
		if kept {
			d.Notes = append(d.Notes, "Kept, not counted")
		}
		if err == nil && !frozen(freeze, time.Now()) {
			extra(ctx, d, dev, cats)
		}
		var sum int64
		for _, c := range cats {
			if c.Apparent <= 2*c.Bytes {
				c.Apparent = 0
			}
			sum += c.Bytes
			d.Breakdown = append(d.Breakdown, *c)
		}
		d.Shared = max(0, sum-d.Used)
		d.Unseen = max(0, d.Used-sum)
		if d.Unseen > 0 {
			d.Breakdown = append(d.Breakdown, Category{Name: "cannot-look-inside", Bytes: d.Unseen})
		}
		slices.SortFunc(d.Breakdown, func(a, b Category) int {
			if a.Bytes == b.Bytes {
				return strings.Compare(a.Name, b.Name)
			}
			return cmp.Compare(b.Bytes, a.Bytes)
		})
	}
	return ds
}
