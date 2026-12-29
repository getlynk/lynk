package site

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type staging struct {
	*job
	ctx       context.Context
	paths     map[string]string
	moving    bool
	dirs      []string
	stageName string
	progress  *meter
	previous  snapshot
	done      *os.File
	roots     map[string][]byte
	preserve  bool
	mac       map[string][]entry
	original  map[string][]entry
	committed bool
	times     map[string]string
}

func (j *job) space(ctx context.Context, path string, need int64) error {
	if !exists(path) {
		if e := os.MkdirAll(path, 0700); e != nil {
			return e
		}
	}
	var free bytes.Buffer
	if e := j.volume(ctx, path, false, nil, &free, `df -B1 --output=avail . | tail -1`); e != nil {
		return e
	}
	var size int64
	if _, e := fmt.Fscan(&free, &size); e != nil || size < need {
		return errors.New("insufficient space on " + path)
	}
	return nil
}
func (x *staging) stage(r io.Reader, key string, list []entry) error {
	dir := x.paths[key]
	if dir == "" {
		return errors.New("unknown restore folder")
	}
	if len(list) == 0 || list[0].Path != "." || list[0].Type != "d" {
		return errors.New("the backup lacks the folder itself")
	}
	if x.moving {
		if err := x.emptyVolume(x.ctx, dir, x.paths); err != nil && !x.returning(x.ctx, dir) {
			return err
		}
	}
	var need int64
	link := x.moving && x.canLink(dir)
	for _, v := range list {
		if !link || v.Hash == "" {
			need += v.Space + 4096
		}
	}
	if err := x.space(x.ctx, dir, need); err != nil {
		return err
	}
	desktop, err := x.desktop(x.ctx, dir)
	if err != nil {
		return err
	}
	if desktop {
		info, err := os.Stat(dir)
		if err != nil {
			return err
		}
		at := info.ModTime()
		old := []entry{{Path: ".", Type: "d", Time: fmt.Sprintf("%d.%09d", at.Unix(), at.Nanosecond())}}
		if err := hostAttrs(dir, old); err != nil {
			return err
		}
		x.original[dir] = old
		x.mac[dir] = list[:1]
	}
	x.times[dir] = list[0].Time
	x.dirs = append(x.dirs, dir)
	if err := x.mark(x.recordForSwap(), "staged"); err != nil {
		return err
	}
	if err = x.volume(x.ctx, dir, true, nil, nil, `mkdir "$1";mkdir "$1/new" "$1/old"`, "prepare", x.stageName); err != nil {
		return err
	}
	if desktop {
		if err = desktopFolders(filepath.Join(dir, x.stageName, "new"), list); err != nil {
			return err
		}
	}
	var linked []bool
	if x.moving {
		if desktop {
			linked = make([]bool, len(list))
		}
		if err = x.reuse(dir, list, linked); err != nil {
			return err
		}
	}
	var root bytes.Buffer
	rejected := make(chan error, 1)
	input := pipe(func(w io.Writer) error {
		for i := range list {
			if x.moving && list[i].Hash != "" {
				x.progress.advance(list[i])
				if x.done != nil {
					if _, err := fmt.Fprintln(x.done, list[i].Hash, list[i].Content); err != nil {
						return err
					}
				}
				continue
			}
			dest := w
			if desktop && list[i].Type == "d" {
				dest = io.Discard
			}
			if i == 0 {
				dest = io.MultiWriter(dest, &root)
			}
			if err := x.progress.track(r, list[i], func(input io.Reader) error { return copyRecord(input, dest, &list[i]) }); err != nil {
				rejected <- fmt.Errorf("damaged record %s/%s. Use --skip-damaged for the rest: %w", key, list[i].Path, err)
				return err
			}
			if x.done != nil {
				if _, err := fmt.Fprintln(x.done, list[i].Hash, list[i].Content); err != nil {
					return err
				}
			}
			if err := fits(desktop, list[i]); err != nil {
				rejected <- err
				return err
			}
		}
		_, e := w.Write(make([]byte, 1024))
		return e
	})
	defer input.Close()
	e := x.volume(x.ctx, dir, true, input, nil, `
 tar -b 1 --numeric-owner --same-owner --same-permissions $2 -C "$1/new" -xf -
 `, "stage", x.stageName, special(desktop))
	// tar can report a truncated stream when we reject a record.
	select {
	case err := <-rejected:
		return err
	default:
	}
	if e != nil {
		return e
	}
	if desktop {
		if e := x.finishDesktop(x.ctx, dir, x.stageName+"/new", list, linked); e != nil {
			return e
		}
	}
	x.roots[dir] = append(root.Bytes(), make([]byte, 1024)...)
	got, e := x.volumeList(x.ctx, dir, x.stageName+"/new")
	if e != nil {
		return e
	}
	return verifyList(list, got)
}
func (x *staging) cleanup() error {
	if x.preserve {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(x.ctx), time.Hour)
	defer cancel()
	var result error
	for _, dir := range x.dirs {
		// Removing the stage changes the root timestamp. Restore it last.
		prepareDelete(filepath.Join(dir, x.stageName))
		script := `rm -rf -- "$1"`
		if x.committed && x.mac[dir] == nil {
			script += `; touch -m -d "@$2" .`
		}
		e := x.volume(ctx, dir, true, nil, nil, script, "cleanup", x.stageName, x.times[dir])
		if e == nil && x.mac[dir] != nil {
			root := x.original[dir]
			if x.committed {
				root = x.mac[dir]
			}
			e = restoreHost(dir, root)
		}
		if e != nil {
			x.report(ctx, "cleanup", e)
			result = errors.Join(result, e)
		}
	}
	if result == nil {
		os.Remove(x.path(journal))
	}
	return result
}

// Docker Desktop's shared folders hold neither ACLs nor Linux attributes.
func special(desktop bool) string {
	if desktop {
		return ""
	}
	return "--xattrs --acls"
}

// Move only branches which do not contain another mounted data folder.
const transfer = `
 transfer(){
  src=$1; dst=$2; shift 2
  if test "$#" = 0; then
  find "$src" -mindepth 1 -maxdepth 1 ! -name "$stage" ! -name '.lynk-before-*' ! -name '.lynk-transfer-*' -exec mv -t "$dst" -- {} +
  return
 fi
 for item in "$src"/* "$src"/.[!.]* "$src"/..?*; do
   test -e "$item" || test -L "$item" || continue
   name=${item##*/}
   case "$name" in .lynk-before-*|.lynk-transfer-*|"$stage") continue;; esac
   protected=no
   for child in "$@";do
    case "$child" in "$name") protected=yes;break;; "$name"/*) protected=sub;; esac
   done
   case "$protected" in
    yes) continue;;
    sub) (
     test -d "$item" && test ! -L "$item" || exit 1
     test ! -L "$dst/$name" || exit 1
     for child in "$@";do shift;case "$child" in "$name"/*) set -- "$@" "${child#*/}";; esac;done
     meta=$(mktemp "$PWD/$stage/meta.XXXXXX")
     tar --numeric-owner --format=posix --xattrs --acls --no-recursion -C "$src" -cf "$meta" -- "$name"
     tar --numeric-owner --xattrs --acls --same-owner --same-permissions -C "$dst" -xf "$meta"
     (transfer "$item" "$dst/$name" "$@")
     tar --numeric-owner --xattrs --acls --same-owner --same-permissions -C "$dst" -xf "$meta"
     rm "$meta"
    );;
    *) mv -- "$item" "$dst/" ;;
   esac
  done
 }
`
const swapScript = transfer + `
 stage=$1
 test ! -e "$stage/undoing" || exit 1
 if test ! -f "$stage/root.tar";then
 tar --numeric-owner $2 --format=posix --no-recursion -cf "$stage/root.tmp" .
 sync "$stage/root.tmp"; mv "$stage/root.tmp" "$stage/root.tar"; sync "$stage"
 fi
 if test ! -f "$stage/swapping";then
 (shift 2;transfer . "$stage/old" "$@")
 sync -f .
 touch "$stage/swapping"; sync "$stage"
 fi
 (shift 2;transfer "$stage/new" . "$@")
 tar -b 1 --numeric-owner --same-owner --same-permissions $2 -xf -
 sync -f .
`
const undoScript = transfer + `
 stage=$1
 touch "$stage/undoing"; sync "$stage"
 if test -f "$stage/swapping";then
 (shift 2;transfer . "$stage/new" "$@"); sync -f .; rm "$stage/swapping"; sync "$stage"
 fi
 (shift 2;transfer "$stage/old" . "$@")
 test ! -f "$stage/root.tar" || tar --numeric-owner --same-owner --same-permissions $2 -xf "$stage/root.tar" || echo "Could not read original folder metadata" >&2
 sync -f .
`

func (j *job) receiveData(ctx context.Context, s Site, r io.Reader, tmp string, moving bool) (err error) {
	action := "Restoring"
	if moving {
		action = "Moving"
	}
	r = &transferReader{ctx, r, j, action}
	if !containerized(s) {
		prev := snapshot{}
		if moving {
			prev = j.prev
		}
		snap, e := receiveSnapshot(r, tmp, filepath.Join(j.moveCache(), "static"), prev, !moving, moving)
		if e != nil {
			return e
		}
		if j.priming {
			return nil
		}
		return j.applySnapshot(ctx, s, tmp, snap, moving)
	}
	if e := mounted(s); e != nil {
		return e
	}
	x := &staging{job: j, paths: j.folders(s, false), ctx: ctx, moving: moving, stageName: ".lynk-before-" + time.Now().UTC().Format(stamp), roots: map[string][]byte{}, mac: map[string][]entry{}}

	if moving {
		x.previous = j.prev
	}
	x.original = map[string][]entry{}
	x.times = map[string]string{}
	defer func() {
		if x.done != nil {
			x.done.Close()
		}
		if err != nil && moving && j.receiving && !x.preserve && len(x.dirs) > 0 && x.advanceCheckpoint(context.WithoutCancel(ctx), s, true) == nil {
			rec := x.recordForSwap()
			rec.Step = "staged"
			if j.remember(rec) == nil {
				x.preserve = true
				os.Remove(j.path(journal))
			}
		}
		if cleanup := x.cleanup(); cleanup != nil {
			err = errors.Join(err, cleanup)
		}
	}()
	snap, e := receiveSnapshot(r, tmp, "", x.previous, !moving, moving, x)
	if e != nil {
		return e
	}
	if x.done != nil {
		if e = x.done.Sync(); e != nil {
			return e
		}
	}
	for i, v := range s.Data {
		if !v.Read && snap.Targets[fmt.Sprintf("host%d", i)] != v.Inside {
			return errors.New("restore target differs")
		}
	}
	for key := range x.paths {
		if snap.skipped(key) && !moving {
			continue
		}
		if key != "data" && len(snap.Folders[key]) == 0 {
			return errors.New("missing folder in backup")
		}
	}
	for i, v := range s.Data {
		if v.Read {
			x.paths[fmt.Sprintf("read%d", i)] = v.Host
		}
	}
	for key, omitted := range snap.Omitted {
		for _, p := range omitted {
			if p != "." && filepath.IsLocal(p) {
				x.paths["omit/"+key+"/"+p] = filepath.Join(x.paths[key], p)
			}
		}
	}
	if moving && j.receiving {
		if e = x.advanceCheckpoint(ctx, s, false); e != nil {
			return e
		}
		if j.priming {
			rec := x.recordForSwap()
			rec.Step = "staged"
			if e = j.remember(rec); e != nil {
				return e
			}
			x.preserve = true
			if e = os.Remove(j.path(journal)); e != nil && !os.IsNotExist(e) {
				return e
			}
			return nil
		}
	}
	ctx = context.WithoutCancel(ctx)
	if e = mounted(s); e != nil {
		return e
	}
	if !moving {
		if e = j.stop(ctx); e != nil {
			return e
		}
	}
	rec := x.recordForSwap()
	if e = j.mark(rec, "swapping"); e != nil {
		return e
	}
	x.preserve = true
	for i, dir := range x.dirs {
		if e = x.swap(ctx, dir, i); e != nil {
			return errors.Join(e, j.undoRestore(ctx, s))
		}
	}
	if e = j.mark(rec, "swapped"); e != nil {
		return e
	}
	if moving && !j.receiving {
		x.preserve = false
		x.committed = true
	}
	return nil
}
func (x *staging) recordForSwap() restoreRecord {
	return restoreRecord{Stage: x.stageName, Folders: x.dirs, Original: x.original, Move: x.moving, Protected: slices.Collect(maps.Values(x.paths))}
}
func (x *staging) swap(ctx context.Context, dir string, i int) error {
	if err := x.transferStage(ctx, dir, x.recordForSwap(), swapScript, bytes.NewReader(x.roots[dir])); err != nil {
		return err
	}
	if list := x.mac[dir]; list != nil {
		if err := restoreHost(dir, list); err != nil {
			return err
		}
	}
	if x.afterSwap != nil {
		return x.afterSwap(i)
	}
	return nil
}
func (m *manager) cleanPartials() {
	dirs, _ := os.ReadDir(m.Data("sites"))
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		j := m.lock(dir.Name())
		if j == nil {
			continue
		}
		if err := j.quarantine(); err != nil {
			j.unlock()
			continue
		}
		if !exists(j.path(journal)) {
			entries, _ := os.ReadDir(j.dir)
			for _, v := range entries {
				if v.IsDir() && (strings.HasPrefix(v.Name(), ".restore-") || strings.HasPrefix(v.Name(), ".move-")) {
					if err := os.RemoveAll(j.path(v.Name())); err != nil {
						m.Log.Error("partial copy", "error", err)
					}
				}
			}
		} else if s, e := Get(m.Settings(), j.name); e == nil && s.On == m.Name && mounted(s) == nil || e != nil && j.record().Static && j.record().Step == "swapping" {
			j.resolve(context.Background(), s)
		}
		j.unlock()
	}
	var stores map[string]string
	if read(m.Data("backup-disks.json"), &stores) != nil {
		return
	}
	for dir, mount := range stores {
		if !isMount(mount) {
			continue
		}
		entries, _ := os.ReadDir(dir)
		for _, v := range entries {
			if !v.IsDir() || !strings.HasPrefix(v.Name(), ".") {
				continue
			}
			if _, err := time.Parse(stamp, v.Name()[1:]); err != nil && v.Name() != ".warm" {
				continue
			}
			if err := os.RemoveAll(filepath.Join(dir, v.Name())); err != nil {
				m.Log.Error("partial backup", "error", err)
			}
		}
	}
}
