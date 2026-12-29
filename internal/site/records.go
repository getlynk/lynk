package site

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Check cancellation between local chunks, even when hashing or linking
// means we would not otherwise touch the HTTP connection.
type checkedWriter struct {
	ctx context.Context
	out io.Writer
}

func (w checkedWriter) Write(b []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.out.Write(b)
}

func recordOK(ctx context.Context, root string, v entry, all bool) bool {
	if ctx.Err() != nil {
		return false
	}
	path := recordPath(root, "", v.Path)
	info, e := os.Stat(path)
	if e != nil || info.Size() < 512 || info.Size()%512 != 0 {
		return false
	}
	// Read a rotating thirtieth of large records. Tiny records cost little to check.
	slot := sha256.Sum256([]byte(v.Path))
	if !all && info.Size() > 65536 && int64(slot[0]%30) != time.Now().Unix()/86400%30 {
		return true
	}
	f, e := os.Open(path)
	if e != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	_, e = io.Copy(checkedWriter{ctx, h}, f)
	return e == nil && fmt.Sprintf("%x", h.Sum(nil)) == v.Hash
}

// The origin is local to the receiver. The sender only sees the inventory.
func (s *snapshot) overlay(ctx context.Context, root string, other snapshot, scrub bool) {
	if s.Folders == nil {
		*s = other
		s.Folders = map[string][]entry{}
	}
	if s.Docker != other.Docker {
		return
	}
	full := strings.HasPrefix(filepath.Base(root), ".resume-")
	for key, list := range other.Folders {
		if s.Targets[key] != other.Targets[key] {
			continue
		}
		if s.Folders[key] == nil {
			s.Folders[key] = list[:0]
		}
		for _, v := range list {
			if ctx.Err() != nil {
				return
			}
			if !scrub || recordOK(ctx, filepath.Join(root, key), v, full) {
				v.origin = root
				s.Folders[key] = append(s.Folders[key], v)
			}
		}
	}
}

func (s *snapshot) omitDamage(key string, bad map[string]bool) []string {
	var damaged []string
	list := s.Folders[key]
	groups := map[string]bool{}
	for i, v := range list {
		if !bad[v.Path] {
			continue
		}
		if v.Type == "d" && rebuildDirectory(&list[i]) {
			delete(bad, v.Path)
			damaged = append(damaged, filepath.Join(key, v.Path))
			continue
		}
		if v.Group != "" {
			groups[v.Group] = true
		}
	}
	s.Folders[key] = slices.DeleteFunc(list, func(v entry) bool {
		if !bad[v.Path] && !groups[v.Group] {
			return false
		}
		damaged = append(damaged, filepath.Join(key, v.Path))
		return true
	})
	slices.Sort(damaged)
	return damaged
}

// A damaged directory record need not cost the files under it. The manifest
// still has its basic metadata. Report the path because extended attributes
// in the lost record cannot be recovered.
func rebuildDirectory(v *entry) bool {
	mode, e := strconv.ParseInt(v.Mode, 8, 64)
	if e != nil {
		return false
	}
	h := &tar.Header{Name: v.Path, Typeflag: tar.TypeDir, Mode: mode, Format: tar.FormatPAX}
	if _, e = fmt.Sscanf(v.Owner, "%d:%d", &h.Uid, &h.Gid); e != nil {
		return false
	}
	sec, frac, docker := strings.Cut(v.Time, ".")
	t, e := strconv.ParseInt(sec, 10, 64)
	if e != nil {
		return false
	}
	if docker {
		if len(frac) < 9 {
			return false
		}
		ns, e := strconv.ParseInt(frac[:9], 10, 64)
		if e != nil {
			return false
		}
		h.ModTime = time.Unix(t, ns)
	} else {
		h.ModTime = time.Unix(0, t)
	}
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	if tw.WriteHeader(h) != nil || tw.Flush() != nil {
		return false
	}
	v.rebuilt = b.String()
	v.Hash = fmt.Sprintf("%x", sha256.Sum256(b.Bytes()))
	return true
}

// Only a failed read or an explicit salvage request needs this extra pass.
// Use the same uid and mount as tar. A failed helper is never permission to
// omit the whole folder.
func (j *job) relock() {
	for {
		if fresh := j.manager.lock(j.name); fresh != nil {
			j.st = fresh.st
			j.live = fresh.live
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (j *job) scan(ctx context.Context, s Site) (map[string]bool, error) {
	key := "warm/" + j.name
	if _, busy := j.busy.LoadOrStore(key, true); busy {
		return nil, errors.New("site busy")
	}
	defer j.busy.Delete(key)
	original := j.Settings().Data["sites/"+j.name+".yaml"]
	j.unlock()
	bad, e := j.unreadable(ctx, s)
	ioError := j.st.DiskError
	j.relock()
	if ioError {
		j.diskError(syscall.EIO)
	}
	if original != j.Settings().Data["sites/"+j.name+".yaml"] {
		return nil, errors.New("site changed during scan. Retry")
	}
	return bad, e
}
func (j *job) unreadable(ctx context.Context, s Site) (map[string]bool, error) {
	snap, err := j.inventory(ctx, s)
	if err != nil {
		return nil, err
	}
	bad := j.omit
	if bad == nil {
		bad = make(map[string]bool)
	}
	progress := j.measure("Checking files", snap)
	defer progress.finish()
	paths := j.folders(s, false)
	for k, list := range snap.Folders {
		if snap.Docker {
			if err := j.checkFiles(ctx, paths[k], list, bad, progress); err != nil {
				return nil, err
			}
			continue
		}
		for _, v := range list {
			if v.Type != "f" {
				progress.advance(v)
				continue
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			f, e := os.OpenInRoot(paths[k], v.Path)
			if e == nil {
				_, e = io.Copy(io.Discard, f)
				f.Close()
			}
			progress.advance(v)
			if errors.Is(e, syscall.EIO) {
				j.st.DiskError = true
			}
			if e != nil && !errors.Is(e, os.ErrNotExist) {
				bad[filepath.Join(paths[k], v.Path)] = true
			}
		}
	}
	return bad, nil
}

// Read the volume once. One status byte per file reports progress without
// buffering file contents or passing names through a line-based protocol.
type scanResults struct {
	root      string
	files     []*entry
	bad       map[string]bool
	progress  *meter
	diskError bool
}

func (s *scanResults) Write(b []byte) (int, error) {
	for i, status := range b {
		if len(s.files) == 0 {
			return i, errors.New("unexpected disk check result")
		}
		v := s.files[0]
		s.files = s.files[1:]
		switch status {
		case 'e':
			s.diskError = true
			fallthrough
		case 'x':
			s.bad[filepath.Join(s.root, v.Path)] = true
		case '.':
		default:
			return i, errors.New("invalid disk check result")
		}
		s.progress.advance(*v)
	}
	return len(b), nil
}
func (j *job) checkFiles(ctx context.Context, root string, list []entry, bad map[string]bool, progress *meter) error {
	var names bytes.Buffer
	results := scanResults{root: root, bad: bad, progress: progress}
	for i, v := range list {
		if v.Type != "f" {
			progress.advance(v)
			continue
		}
		results.files = append(results.files, &list[i])
		names.WriteString("./" + v.Path + "\x00")
	}
	if names.Len() == 0 {
		return nil
	}
	err := j.volume(ctx, root, false, &names, &results, `xargs -0 -r sh -c 'for p do
 if reason=$(LC_ALL=C cat -- "$p" 2>&1 >/dev/null); then printf .
 else
  case "$reason" in
   *": Input/output error") printf e;;
   *": No such file or directory") printf .;;
   *) printf x;;
  esac
 fi
 done' check`)
	if results.diskError {
		j.st.DiskError = true
	}
	if err == nil && len(results.files) != 0 {
		return errors.New("disk check interrupted")
	}
	return err
}
