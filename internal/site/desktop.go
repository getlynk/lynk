package site

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"golang.org/x/sys/unix"
)

func desktopFS(magic string) bool {
	return runtime.GOOS == "darwin" && strings.TrimSpace(magic) == "6a656a63"
}

// Docker Desktop's shared filesystem hides host xattrs and ignores fchown.
// Keep user attributes only. Docker's private ownership xattr is not portable.
func hostAttrs(dir string, list []entry) error {
	root, e := os.OpenRoot(dir)
	if e != nil {
		return e
	}
	defer root.Close()
	for i, v := range list {
		if v.Type != "f" && v.Type != "d" {
			continue
		}
		f, e := root.OpenFile(v.Path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		if e != nil {
			return e
		}
		attrs, e := readAttrs(int(f.Fd()))
		f.Close()
		if e != nil {
			return e
		}
		if len(attrs) > 0 {
			b, err := json.Marshal(attrs)
			if err != nil {
				return err
			}
			list[i].UserAttrs = string(b)
		}
	}
	return nil
}
func readAttrs(fd int) (map[string][]byte, error) {
	n, e := unix.Flistxattr(fd, nil)
	if e != nil || n == 0 {
		return nil, e
	}
	buf := make([]byte, n)
	n, e = unix.Flistxattr(fd, buf)
	if e != nil {
		return nil, e
	}
	attrs := map[string][]byte{}
	for k := range strings.SplitSeq(string(buf[:n]), "\x00") {
		if !strings.HasPrefix(k, "user.") {
			continue
		}
		n, e := unix.Fgetxattr(fd, k, nil)
		if e != nil {
			return nil, e
		}
		b := make([]byte, n)
		n, e = unix.Fgetxattr(fd, k, b)
		if e != nil {
			return nil, e
		}
		attrs[k] = b[:n]
	}
	return attrs, nil
}

func restoreHost(dir string, list []entry) error {
	return restoreHostMetadata(dir, list, true)
}

func restoreHostMetadata(dir string, list []entry, setAttrs bool) error {
	root, e := os.OpenRoot(dir)
	if e != nil {
		return e
	}
	defer root.Close()
	for _, v := range list {
		if setAttrs && (v.UserAttrs != "" || v.Path == ".") {
			var attrs map[string][]byte
			if v.UserAttrs != "" {
				if e = json.Unmarshal([]byte(v.UserAttrs), &attrs); e != nil {
					return e
				}
			}
			f, e := root.OpenFile(v.Path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
			if e != nil {
				return e
			}
			e = replaceAttrs(int(f.Fd()), attrs, v.Path == ".")
			f.Close()
			if e != nil {
				return e
			}
		}
		if v.Type == "d" || v.Type == "l" {
			sec, frac, _ := strings.Cut(v.Time, ".")
			s, e := strconv.ParseInt(sec, 10, 64)
			if e != nil {
				return e
			}
			ns, e := strconv.ParseInt((frac + "000000000")[:9], 10, 64)
			if e != nil {
				return e
			}
			// The container rounds directory and symlink times to whole seconds.
			p, e := root.Open(filepath.Dir(v.Path))
			if e != nil {
				return e
			}
			ts := unix.NsecToTimespec(time.Unix(s, ns).UnixNano())
			e = unix.UtimesNanoAt(int(p.Fd()), filepath.Base(v.Path), []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW)
			p.Close()
			if e != nil {
				return e
			}
		}
	}
	return nil
}

func replaceAttrs(fd int, attrs map[string][]byte, root bool) error {
	// The mount root survives a swap. Drop user attributes introduced by
	// the other version, including when rolling back to an empty set.
	if root {
		old, err := readAttrs(fd)
		if err != nil {
			return err
		}
		for k := range old {
			if _, ok := attrs[k]; !ok {
				if err = unix.Fremovexattr(fd, k); err != nil {
					return err
				}
			}
		}
	}
	for k, b := range attrs {
		if !strings.HasPrefix(k, "user.") {
			return errors.New("invalid user attribute")
		}
		if err := unix.Fsetxattr(fd, k, b, 0); err != nil {
			return err
		}
	}
	return nil
}

func (j *job) desktop(ctx context.Context, dir string) (bool, error) {
	if runtime.GOOS != "darwin" {
		return false, nil
	}
	var b bytes.Buffer
	e := j.volume(ctx, dir, false, nil, &b, "stat -f -c %t .")
	return desktopFS(b.String()), e
}

// What tar cannot set through the shared folder is set here, in the container
// for owners and on the Mac for user attributes and exact times.
func (j *job) finishDesktop(ctx context.Context, dir, sub string, list []entry, linked []bool) error {
	var owners, modes bytes.Buffer
	var hostModes []int
	root, err := os.OpenRoot(filepath.Join(dir, sub))
	if err != nil {
		return err
	}
	defer root.Close()
	for i, v := range list {
		if linked != nil && linked[i] {
			continue
		}
		if v.Type == "d" || v.Type == "f" {
			mode, e := strconv.ParseUint(v.Mode, 8, 32)
			if e != nil {
				return e
			}
			if v.Type == "f" && mode&0200 == 0 {
				if e = root.Chmod(v.Path, fs.FileMode(mode)|0200); e != nil {
					return e
				}
			}
			if v.Type == "d" || mode&0200 == 0 {
				hostModes = append(hostModes, i)
				fmt.Fprintf(&modes, "%s\x00./%s\x00", v.Mode, v.Path)
			}
		}
		fmt.Fprintf(&owners, "%s\x00./%s\x00", v.Owner, v.Path)
	}
	if e := j.volume(ctx, dir, true, &owners, nil, `cd "$1"; xargs -0 -r -n2 chown -h --`, "owners", sub); e != nil {
		return e
	}
	if modes.Len() > 0 {
		if e := j.volume(ctx, dir, true, &modes, nil, `cd "$1"; xargs -0 -r -n2 chmod --`, "modes", sub); e != nil {
			return e
		}
	}
	// Desktop stores a Linux mode separately. Set the real Mac mode last
	// so chown and chmod still have permission to update that metadata.
	for _, i := range hostModes {
		v := list[i]
		mode, _ := strconv.ParseUint(v.Mode, 8, 32)
		if err = root.Chmod(v.Path, fs.FileMode(mode)); err != nil {
			return err
		}
	}
	return restoreHost(filepath.Join(dir, sub), list)
}

// A backup is never restored with a part of it left out in silence.
func fits(desktop bool, v entry) error {
	if desktop && v.Linux {
		return errors.New("Docker Desktop cannot restore Linux ACLs or extended attributes on this mount")
	}
	if !desktop && v.UserAttrs != "" {
		return errors.New("this backup needs a Docker Desktop shared folder to restore user attributes")
	}
	return nil
}

// On Desktop even find can fail to stat an unreadable file. For --skip-damaged
// only, list names on the Mac and let GNU find supply the container metadata.
func desktopPaths(ctx context.Context, dir string, omit map[string]bool) (*bytes.Buffer, []entry, error) {
	root, e := os.OpenRoot(dir)
	if e != nil {
		return nil, nil, e
	}
	defer root.Close()
	var names bytes.Buffer
	var skipped []entry
	err := fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if strings.HasPrefix(name, ".lynk-before-") || strings.HasPrefix(name, ".lynk-transfer-") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			path := filepath.Join(dir, name)
			if !omit[path] {
				f, e := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
				if e == nil {
					f.Close()
				} else if errors.Is(e, fs.ErrPermission) || errors.Is(e, unix.EIO) {
					omit[path] = true
				} else {
					return e
				}
			}
			if omit[path] {
				skipped = append(skipped, entry{Path: name, Type: "unreadable"})
				return nil
			}
		}
		names.WriteString(name)
		names.WriteByte(0)
		return nil
	})
	return &names, skipped, err
}

// Container root cannot override Mac permissions. Open only directories
// being discarded, never symlinks or files that may share live inodes.
func prepareDelete(path string) {
	if runtime.GOOS != "darwin" {
		return
	}
	// Keep deletion itself responsible for reporting inaccessible paths.
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			if st, e := d.Info(); e == nil && st.Mode()&0200 == 0 {
				if f, e := os.OpenFile(p, unix.O_DIRECTORY|unix.O_NOFOLLOW, 0); e == nil {
					_ = f.Chmod(st.Mode() | 0700)
					f.Close()
				}
			}
		}
		return nil
	})
}

// Desktop enforces parent permissions during both cp --parents and tar.
// Keep directories writable until every file and owner is in place.
func desktopFolders(dir string, list []entry) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, v := range list {
		if v.Type == "d" {
			if err := root.MkdirAll(v.Path, 0700); err != nil {
				return err
			}
		}
	}
	return nil
}

// macOS requires write permission on a directory when its parent changes.
// Track the original modes by inode on the same disk so undo can finish
// even if the daemon died between chmod, rename and restoring the modes.
func (j *job) transferStage(ctx context.Context, dir string, rec restoreRecord, script string, input io.Reader) error {
	desktop := rec.Original[dir] != nil
	run := func() error {
		return j.volume(ctx, dir, true, input, nil, stageArgs(script, rec.Stage, dir, rec.Protected, desktop)...)
	}
	stage := filepath.Join(dir, rec.Stage)
	if !desktop || !exists(filepath.Join(stage, "old")) {
		return run()
	}
	modes := map[uint64]fs.FileMode{}
	file := filepath.Join(stage, "modes.json")
	if err := read(file, &modes); err != nil && !os.IsNotExist(err) {
		return err
	}
	visit := func(fn func(string, uint64, fs.FileMode) error) error {
		for _, base := range []string{dir, filepath.Join(stage, "new"), filepath.Join(stage, "old")} {
			children, err := os.ReadDir(base)
			if err != nil {
				return err
			}
			for _, child := range children {
				if !child.IsDir() || strings.HasPrefix(child.Name(), ".lynk-before-") || strings.HasPrefix(child.Name(), ".lynk-transfer-") || slices.Contains(rec.Protected, filepath.Join(dir, child.Name())) {
					continue
				}
				st, err := child.Info()
				if err != nil {
					return err
				}
				if err = fn(filepath.Join(base, child.Name()), st.Sys().(*syscall.Stat_t).Ino, st.Mode()); err != nil {
					return err
				}
			}
		}
		return nil
	}
	var open []string
	err := visit(func(p string, ino uint64, mode fs.FileMode) error {
		if mode&0200 == 0 {
			modes[ino] = mode
			open = append(open, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(modes) == 0 {
		return run()
	}
	if err = node.WriteJSON(file, modes); err != nil {
		return err
	}
	if err = syncDir(stage); err != nil {
		return err
	}
	chmod := func(p string, mode fs.FileMode) error {
		f, e := os.OpenFile(p, unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
		if e != nil {
			return e
		}
		defer f.Close()
		return f.Chmod(mode)
	}
	for _, p := range open {
		if err = chmod(p, 0700); err != nil {
			break
		}
	}
	if err == nil {
		err = run()
	}
	restore := visit(func(p string, ino uint64, mode fs.FileMode) error {
		if old, ok := modes[ino]; ok && old != mode {
			return chmod(p, old)
		}
		return nil
	})
	return errors.Join(err, restore)
}

// The download cache lives on the data disk. Its creation and removal
// must not replace the live or just-restored mount timestamp.
func keepDesktopTime(dir string) func() {
	if runtime.GOOS == "darwin" {
		if st, e := os.Stat(dir); e == nil {
			return func() { _ = os.Chtimes(dir, st.ModTime(), st.ModTime()) }
		}
	}
	return func() {}
}
