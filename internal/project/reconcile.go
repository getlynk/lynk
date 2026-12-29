package project

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

// Each machine commits independently. The encrypted blob IDs, unlike
// the commit IDs, are identical everywhere a revision was received.
type reply struct {
	snapshot
	History []string
}
type alternative struct {
	Machine string
	Value   entry
	Removed bool
}

func historyOf(ctx context.Context, dir, name string) ([]string, map[string]string, error) {
	out, e := git(ctx, dir, "log", "--format=%H", "--raw", "--no-renames", "--no-abbrev", "--", name+".age")
	if e != nil {
		return nil, nil, errVault
	}
	var ids []string
	commits := map[string]string{}
	var commit string
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 1 {
			commit = line
		}
		if len(fields) == 6 && strings.HasPrefix(line, ":") {
			ids = append(ids, fields[3])
			commits[fields[3]] = commit
		}
	}
	if len(ids) == 0 {
		return nil, nil, errVault
	}
	return ids, commits, nil
}

func describe(ctx context.Context, dir, name string, s snapshot) (reply, error) {
	r := reply{snapshot: s}
	if s.Rev == "" {
		return r, nil
	}
	ids, _, e := historyOf(ctx, dir, name)
	r.History = ids
	return r, e
}

func reconcile(ctx context.Context, n *node.Node, name string, local snapshot, hub reply) (snapshot, error) {
	mine, e := openBook(n, name, local.Data)
	if e != nil {
		return snapshot{}, e
	}
	theirs, e := openBook(n, name, hub.Data)
	if e != nil {
		return snapshot{}, e
	}
	if local.Rev == "" || local.Rev == hub.Rev {
		return hub.snapshot, nil
	}
	if hub.Rev == "" {
		return local, nil
	}
	ids, commits, e := historyOf(ctx, n.Data("vault"), name)
	if e != nil {
		return snapshot{}, e
	}
	// Refuse to mix a concurrent local edit with the earlier snapshot.
	now, e := localVault(n.Data("vault"), name)
	if e != nil || now.Rev != local.Rev {
		return snapshot{}, errConflict
	}
	if slices.Contains(hub.History, ids[0]) || slices.Contains(theirs.Joined, ids[0]) {
		return hub.snapshot, nil
	}
	if len(hub.History) == 0 {
		return snapshot{}, errVault
	}
	if slices.Contains(ids, hub.History[0]) || slices.Contains(mine.Joined, hub.History[0]) {
		return local, nil
	}
	if reflect.DeepEqual(mine.Items, theirs.Items) && reflect.DeepEqual(mine.Conflicts, theirs.Conflicts) && reflect.DeepEqual(mine.Joined, theirs.Joined) {
		if mine.Version > theirs.Version {
			return local, nil
		}
		return hub.snapshot, nil
	}
	base := book{}
	for _, id := range ids {
		if !slices.Contains(hub.History, id) && !slices.Contains(theirs.Joined, id) {
			continue
		}
		raw, e := (&settings.Repo{Dir: n.Data("vault")}).At(ctx, commits[id], name+".age")
		if e != nil {
			return snapshot{}, errVault
		}
		base, e = openBook(n, name, []byte(raw))
		if e != nil {
			return snapshot{}, e
		}
		break
	}
	mergeEntries(&theirs, mine, base, n.Name)
	theirs.Version = max(theirs.Version, mine.Version) + 1
	theirs.Joined = append(theirs.Joined, mine.Joined...)
	theirs.Joined = append(theirs.Joined, ids...)
	slices.Sort(theirs.Joined)
	theirs.Joined = slices.Compact(theirs.Joined)
	b, e := seal(n, theirs)
	return snapshot{digest(b), b}, e
}

func mergeEntries(hub *book, peer, base book, machine string) {
	if hub.Conflicts == nil {
		hub.Conflicts = map[string][]alternative{}
	}
	keys := maps.Clone(peer.Items)
	maps.Copy(keys, base.Items)
	for key := range keys {
		local, ok := peer.Items[key]
		remote, has := hub.Items[key]
		old, was := base.Items[key]
		if ok == was && reflect.DeepEqual(local, old) || ok == has && reflect.DeepEqual(local, remote) {
			continue
		}
		if has == was && reflect.DeepEqual(remote, old) {
			if ok {
				hub.Items[key] = local
			} else {
				delete(hub.Items, key)
			}
		} else {
			hub.Conflicts[key] = append(hub.Conflicts[key], alternative{machine, local, !ok})
		}
	}
	for k, alts := range peer.Conflicts {
		for _, a := range alts {
			if !slices.ContainsFunc(hub.Conflicts[k], func(b alternative) bool { return reflect.DeepEqual(a, b) }) && !slices.ContainsFunc(base.Conflicts[k], func(b alternative) bool { return reflect.DeepEqual(a, b) }) {
				hub.Conflicts[k] = append(hub.Conflicts[k], a)
			}
		}
	}
}

// MergeVault reconciles local revisions with a verified backup before activation.
func MergeVault(ctx context.Context, n *node.Node, dir string) error {
	done, e := lock(ctx, n, "vault")
	if e != nil {
		return e
	}
	defer done()
	secrets, e := secretVersions(ctx, n, dir)
	if e != nil {
		return e
	}
	names := n.Settings().Names("projects")
	backups := map[string]reply{}
	for _, name := range names {
		s, e := localVault(dir, name)
		if e != nil {
			return e
		}
		if _, e = openBook(n, name, s.Data); e != nil {
			return e
		}
		backups[name], e = describe(ctx, dir, name, s)
		if e != nil {
			return e
		}
	}
	local := n.Data("vault")
	if missing(local) {
		return nil
	}
	damaged := missing(filepath.Join(vaultGit(local), "HEAD"))
	if !damaged {
		_, e = git(ctx, local, "fsck", "--full", "--strict")
		damaged = e != nil
	}
	if !damaged {
		versions, e := secretVersions(ctx, n, local)
		damaged = e != nil
		for name, version := range versions {
			if version <= secrets[name] {
				continue
			}
			s, e := localVault(local, secretDir+name)
			if e != nil {
				return e
			}
			if e = commitVault(ctx, dir, secretDir+name, s.Data, "Recover secret "+name); e != nil {
				return e
			}
		}
	}
	for _, name := range names {
		if damaged {
			break
		}
		here, e := localVault(local, name)
		if e != nil {
			damaged = true
			break
		}
		next, e := reconcile(ctx, n, name, here, backups[name])
		if errors.Is(e, errVault) {
			damaged = true
			break
		}
		if e != nil {
			return e
		}
		if next.Rev != backups[name].Rev {
			if e = commitVault(ctx, dir, name, next.Data, "Recover "+name); e != nil {
				return e
			}
		}
	}
	if !damaged {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if missing(filepath.Join(vaultGit(dir), "HEAD")) {
		return errVault
	}
	if _, err := git(ctx, dir, "fsck", "--full", "--strict"); err != nil {
		return errVault
	}
	path := local + ".damaged-" + time.Now().UTC().Format("20060102T150405.000000000")
	if e = os.Rename(local, path); e != nil {
		return e
	}
	msg := fmt.Sprintf("Set aside the damaged local vault at %s. Using the backup.", path)
	if c, ok := ctx.(*cli.Ctx); ok {
		c.Note("%s", msg)
	} else {
		slog.Warn(msg)
	}
	return nil
}
