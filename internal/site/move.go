package site

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/getlynk/lynk/internal/node"
)

// Backup keys follow the original order. Match new host paths by the
// container path so reordered --data flags never send a file to another disk.
func (s *Site) remap(data []Folder) error {
	if len(s.Data) != len(data) {
		return errors.New("provide one destination per data folder")
	}
	for i, v := range s.Data {
		k := slices.IndexFunc(data[i:], func(d Folder) bool { return d.Inside == v.Inside && d.Read == v.Read })
		if k < 0 {
			return fmt.Errorf("missing destination for %s", v.Inside)
		}
		// Preserve argument order among services with the same target.
		chosen := data[i+k]
		copy(data[i+1:i+k+1], data[i:i+k])
		data[i] = chosen
	}
	if s.Kind == "stack" {
		moved := map[string]string{}
		used := map[string]string{}
		for i, d := range data {
			old := s.Data[i].Host
			if other := used[d.Host]; other != "" && other != old {
				return fmt.Errorf("ambiguous --data: %s and %s cannot share %s", old, other, d.Host)
			}
			if prior := moved[old]; prior != "" && prior != d.Host {
				return fmt.Errorf("ambiguous destination for %s", old)
			}
			moved[old] = d.Host
			used[d.Host] = old
		}
		for original, current := range s.BindSources {
			if to := moved[current]; to != "" {
				if other := moved[original]; other != "" && other != to {
					return fmt.Errorf("ambiguous destination for %s", original)
				}
				moved[original] = to
			}
		}
		for from, to := range moved {
			if from == to {
				delete(moved, from)
			}
		}
		s.BindSources = moved
	}
	s.Data = data
	return nil
}

// A move copies into a hidden folder on each destination disk. Checkpoints
// contain only the inventory and the hashes of completed records.
type movePass struct{}
type incoming struct {
	Paths map[string]string
	Stage string
}

func (j *job) moveCache() string { return j.Data("incoming", j.name) }
func (j *job) base(ctx context.Context, s Site, verify bool) snapshot {
	dir := j.moveCache()
	if !containerized(s) {
		var base snapshot
		if readManifest(filepath.Join(dir, "static"), &base) != nil {
			return snapshot{}
		}
		base.ID = "static"
		if verify {
			for k, list := range base.Folders {
				base.Folders[k] = slices.DeleteFunc(list, func(v entry) bool { return !recordOK(ctx, filepath.Join(dir, "static", k), v, true) })
			}
		}
		return base
	}
	var loc incoming
	if read(filepath.Join(dir, "location"), &loc) != nil {
		return snapshot{}
	}
	if _, e := copyDate(loc.Stage); e != nil {
		return snapshot{}
	}
	prev, ok := resumed(dir)
	if !ok {
		return snapshot{}
	}
	prev.ID = loc.Stage
	paths := j.folders(s, false)
	for k, list := range prev.Folders {
		root := loc.Paths[k]
		if paths[k] != root || root == "" {
			delete(prev.Folders, k)
			continue
		}
		if !verify {
			continue
		}
		sub := loc.Stage + "/new"
		got, err := j.volumeList(ctx, root, sub)
		if err != nil {
			delete(prev.Folders, k)
			continue
		}
		sortEntries(got)
		actual := map[string]entry{}
		for _, v := range got {
			actual[v.Path] = v
		}
		var names, sums bytes.Buffer
		for _, v := range list {
			a := actual[v.Path]
			if a.Type == "f" && v.Content != "" && a.Size == v.Size && a.Owner == v.Owner && a.Mode == v.Mode && a.Time == v.Time {
				names.WriteString("./" + v.Path + "\x00")
			}
		}
		if names.Len() == 0 || j.volume(ctx, root, false, &names, &sums, `cd "$1"; xargs -0 sha256sum -z`, "resume", sub) != nil {
			delete(prev.Folders, k)
			continue
		}
		hashes := map[string]string{}
		for sums.Len() > 0 {
			line, e := sums.ReadString(0)
			if e != nil || len(line) < 69 {
				break
			}
			hashes[line[68:len(line)-1]] = line[:64]
		}
		prev.Folders[k] = slices.DeleteFunc(list, func(v entry) bool { return v.Content == "" || hashes[v.Path] != v.Content })
	}
	// Tar must reapply directory metadata after filling in changed files.
	for k, list := range prev.Folders {
		prev.Folders[k] = slices.DeleteFunc(list, func(v entry) bool { return v.Type != "f" || v.Group != "" })
	}
	return prev
}
func (x *staging) checkpoint(s snapshot) error {
	dir := x.moveCache()
	// Keep the last usable inventory until this pass has also succeeded.
	if x.previous.ID != "" {
		dir = filepath.Join(dir, "next")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, e := os.Create(filepath.Join(dir, "done"))
	if e != nil {
		return e
	}
	x.done = f
	if e = node.WriteJSON(filepath.Join(dir, "pending.json"), s); e != nil {
		return e
	}
	return node.WriteJSON(filepath.Join(dir, "location"), incoming{x.paths, x.stageName})
}
func (x *staging) canLink(dir string) bool {
	var index map[string]savedCopy
	return x.previous.ID != "" && read(x.indexPath(), &index) == nil && index[filepath.Join(dir, x.previous.ID)].Why == "upload"
}

// Advance only when the new checkpoint covers the previous one in every
// folder. A broken first record must not displace an almost complete copy.
func (x *staging) advanceCheckpoint(ctx context.Context, s Site, partial bool) error {
	if x.previous.ID == "" {
		return nil
	}
	next := filepath.Join(x.moveCache(), "next")
	if partial {
		snap, ok := resumed(next)
		if !ok {
			return errors.New("no completed records")
		}
		for k, old := range x.previous.Folders {
			count := 0
			for _, v := range snap.Folders[k] {
				if v.Type == "f" && v.Group == "" && v.Content != "" {
					count++
				}
			}
			if count < len(old) {
				return errors.New("previous checkpoint has more records")
			}
		}
	}
	for _, part := range []string{"pending.json", "done", "location"} {
		if e := os.Rename(filepath.Join(next, part), filepath.Join(x.moveCache(), part)); e != nil {
			return e
		}
	}
	return x.dropWarm(ctx, s, x.previous)
}
func (x *staging) reuse(dir string, list []entry, linked []bool) error {
	var files bytes.Buffer
	for _, v := range list {
		if v.Hash == "" {
			continue
		}
		if v.Type != "f" || v.Group != "" {
			return errors.New("invalid move base")
		}
		files.WriteString("./" + v.Path + "\x00")
	}
	if files.Len() == 0 {
		return nil
	}
	if _, e := copyDate(x.previous.ID); e != nil {
		return e
	}
	// Only an upload that will be removed can share inodes with live data.
	mode := "--reflink=auto"
	if x.canLink(dir) {
		mode = "-l"
		if linked != nil {
			for i, v := range list {
				linked[i] = v.Hash != ""
			}
		}
	}
	return x.volume(x.ctx, dir, true, &files, nil, `
 target=$PWD/$2/new
 cd "$1/new"
 xargs -0 -r cp --parents -a "$3" -t "$target" --
 `, "reuse", x.previous.ID, x.stageName, mode)
}
func (j *job) prime(ctx context.Context, q request, s Site, prev snapshot) (snapshot, error) {
	if active(s) && containerized(s) {
		ctx = context.WithValue(ctx, warmKey{}, true)
	}
	body, e := j.stream(context.WithValue(ctx, movePass{}, true), s, prev, true)
	if e != nil {
		return snapshot{}, e
	}
	defer body.Close()
	q.Action = "prime"
	ans, e := send(ctx, j.Node, q.Dest, q, body)
	if e != nil {
		return snapshot{}, e
	}
	if ans.Base == nil {
		return snapshot{}, errors.New("missing move inventory")
	}
	return *ans.Base, nil
}
func (j *job) dropWarm(ctx context.Context, s Site, prev snapshot) error {
	if _, e := copyDate(prev.ID); e != nil {
		return nil
	}
	var index map[string]savedCopy
	if read(j.indexPath(), &index) != nil {
		return nil
	}
	for _, root := range j.folders(s, false) {
		path := filepath.Join(root, prev.ID)
		if index[path].Why != "upload" {
			continue
		}
		prepareDelete(path)
		if err := j.volume(ctx, root, true, nil, nil, `rm -rf -- "$1"`, "release", prev.ID); err != nil {
			return fmt.Errorf("remove move stage: %w", err)
		}
		delete(index, path)
	}
	return node.WriteJSON(j.indexPath(), index)
}

// A committed move no longer needs partial uploads. A returning site may
// have displaced real files. Never remove a nonempty old tree.
func (j *job) finishUploads(ctx context.Context, stage string) {
	var index map[string]savedCopy
	if read(j.indexPath(), &index) != nil {
		return
	}
	for path, v := range index {
		if v.Why != "upload" && !(v.Why == "move" && filepath.Base(path) == stage) {
			continue
		}
		if _, e := copyDate(path); e != nil || v.Path != path || v.Mount != "" && !isMount(v.Mount) {
			continue
		}
		dir := filepath.Dir(path)
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			delete(index, path)
			continue
		}
		if separate(j.Settings(), j.Name, j.name, dir) != nil {
			continue
		}
		restoreTime := keepDesktopTime(dir)
		var result bytes.Buffer
		e := j.volume(ctx, dir, true, nil, &result, `
 test -x .
 if test -e "$1"; then
  at=$(date -r . +%s.%N)
  rmdir "$1/old" 2>/dev/null || exit 0
  rm -rf -- "$1"
  touch -m -d "@$at" .
 fi
 test ! -e "$1" && printf removed`, "release", filepath.Base(path))
		if e != nil {
			j.report(ctx, "cleanup", e)
		} else if result.String() == "removed" {
			restoreTime()
			delete(index, path)
		}
	}
	if e := node.WriteJSON(j.indexPath(), index); e != nil {
		j.report(ctx, "cleanup", e)
	}
}
