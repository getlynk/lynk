package project

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/t3"
)

// How long a linked worktree may be unused before its dev servers and its database copy go.
const serverIdle, copyIdle = 24 * time.Hour, 7 * 24 * time.Hour

type tree struct {
	root, gitdir string
	p            Project
	servers      []instance
	copy         *record
	unused       time.Duration
}

// watched is what LYNK saw so far. It counts only time it looked, so a machine that slept loses nothing.
type watched struct {
	At     time.Time
	Unused map[string]time.Duration // by worktree
}

// idleTrees looks at every linked worktree with a dev server or a database copy, and adds the time since the last look
// to those nobody used. What can't be checked counts as used.
func idleTrees(ctx context.Context, n *node.Node, servers []instance, now time.Time) (map[string]*tree, error) {
	done, e := lock(ctx, n, "idle")
	if e != nil {
		return nil, e
	}
	defer done()
	all := map[string]*tree{}
	add := func(p Project, root string) *tree {
		if t := all[root]; t != nil {
			return t
		}
		if p.mainCheckout(ctx, n, root) {
			return nil
		}
		gitdir, e := git(ctx, root, "rev-parse", "--absolute-git-dir")
		if e != nil {
			return nil
		}
		all[root] = &tree{root: root, gitdir: gitdir, p: p}
		return all[root]
	}
	eachProject(n, func(p Project) {
		if p.Database == nil {
			return
		}
		g, e := database(ctx, n, p)
		if e != nil {
			return
		}
		for _, r := range g.Copies {
			if r.For != "" && !missing(r.For) {
				if t := add(p, r.For); t != nil {
					t.copy = &r
				}
			}
		}
	})
	for _, s := range servers {
		if s.Kind != "dev" || !slices.Contains(s.Can, "stop") {
			continue
		}
		root, e := rootOf(ctx, s.Dir)
		if e != nil {
			continue
		}
		if p, e := Get(n.Settings(), s.Project); e == nil {
			if t := add(p, root); t != nil {
				t.servers = append(t.servers, s)
			}
		}
	}
	var last watched
	if b, e := os.ReadFile(n.State("idle.json")); e == nil {
		_ = json.Unmarshal(b, &last)
	}
	next := watched{At: now, Unused: map[string]time.Duration{}}
	if len(all) > 0 {
		used := usedSince(ctx, n, last.At)
		step := max(0, min(now.Sub(last.At), 10*time.Minute))
		for root, t := range all {
			if before, known := last.Unused[root]; known && !used(t) {
				t.unused = before + step
			}
			next.Unused[root] = t.unused
		}
	}
	return all, node.WriteJSON(n.State("idle.json"), next)
}

// usedSince gathers once what tells whether somebody works in a worktree: a T3 agent or another one, Git, or an open
// connection to its server, such as a browser.
func usedSince(ctx context.Context, n *node.Node, since time.Time) func(*tree) bool {
	working, e := t3.Used(ctx, n, since)
	open := connected(ctx)
	dirs, ps := workingDirs(ctx), processes(ctx)
	if e != nil && !errors.Is(e, t3.ErrNone) || open == nil || len(dirs) == 0 || len(ps) == 0 {
		return func(*tree) bool { return true }
	}
	for pid, dir := range dirs {
		if slices.Contains([]string{"claude", "codex", "agy", "opencode"}, ps[pid].name) {
			working = append(working, dir)
		}
	}
	return func(t *tree) bool {
		if slices.ContainsFunc(working, func(dir string) bool { return within(t.root, node.Real(dir)) }) {
			return true
		}
		files := []string{t.root, filepath.Join(t.gitdir, "HEAD"), filepath.Join(t.gitdir, "index"), filepath.Join(t.gitdir, "logs/HEAD")}
		if t.p.Database != nil {
			files = append(files, filepath.Join(t.root, dbFile(t.p)))
		}
		for _, f := range files {
			if st, e := os.Stat(f); e == nil && !st.ModTime().Before(since) {
				return true
			}
		}
		return slices.ContainsFunc(t.servers, func(s instance) bool {
			return !s.Since.Before(since) || slices.ContainsFunc(s.Ports, func(port int) bool { return open[port] })
		})
	}
}

// connected has the local port of every open TCP connection, or nothing if that can't be read.
var connected = func(ctx context.Context) map[int]bool {
	args := []string{"ss", "-tnH", "state", "established"}
	if runtime.GOOS == "darwin" {
		args = []string{"lsof", "-nP", "-iTCP", "-sTCP:ESTABLISHED", "-Fn"}
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	text := strings.TrimSpace(stdout.String())
	if err != nil {
		var exit *exec.ExitError
		if runtime.GOOS == "darwin" && errors.As(err, &exit) && exit.ExitCode() == 1 && text == "" && strings.TrimSpace(stderr.String()) == "" {
			return map[int]bool{}
		}
		return nil
	}
	out := map[int]bool{}
	for line := range strings.SplitSeq(text, "\n") {
		local := ""
		if f := strings.Fields(line); runtime.GOOS != "darwin" && len(f) > 2 {
			local = f[2]
		} else if name, ok := strings.CutPrefix(line, "n"); ok {
			local, _, _ = strings.Cut(name, "->")
		}
		if port, e := strconv.Atoi(local[strings.LastIndex(local, ":")+1:]); e == nil {
			out[port] = true
		}
	}
	return out
}

// Idle offers to stop the dev servers and drop the database copies of worktrees nobody used for a while. A locked
// worktree, main checkouts, services, containers and named copies stay.
func Idle(ctx context.Context, n *node.Node, offer func(kind, root, label string, do func() error)) error {
	all, e := idleTrees(ctx, n, discover(ctx, n), time.Now())
	if e == nil {
		offerUnused(ctx, n, all, offer)
	}
	return e
}

func offerUnused(ctx context.Context, n *node.Node, all map[string]*tree, offer func(kind, root, label string, do func() error)) {
	for _, root := range slices.Sorted(maps.Keys(all)) {
		t := all[root]
		if !missing(filepath.Join(t.gitdir, "locked")) {
			continue
		}
		days := max(1, int(t.unused.Hours()/24))
		after := fmt.Sprintf(" in %s, unused for %d day%s", root, days, strings.Repeat("s", min(1, days-1)))
		if t.unused >= serverIdle {
			for _, s := range t.servers {
				offer("servers", root, "stop "+s.Name+after, func() error {
					done, e := lock(ctx, n, "servers")
					if e != nil {
						return e
					}
					defer done()
					stopped, e := history(n)
					if e != nil {
						return e
					}
					keepEnv(&s)
					return apply(ctx, n, s, "stop", stopped)
				})
			}
		}
		if t.unused >= copyIdle && t.copy != nil {
			g, e := database(ctx, n, t.p)
			if e != nil || !g.running() || g.free(*t.copy) != nil {
				continue
			}
			offer("databases", root, "drop the "+t.p.Name+" database copy"+after, func() error {
				return withDB(ctx, n, t.p, func(g *postgres) error { return g.park(*t.copy) })
			})
		}
	}
}

// free tells whether the copy of a worktree that is still there may go. A companion holds connections of its own.
func (g *postgres) free(r record) error {
	now := g.Copies[r.Name]
	if now.For == "" || now.OID != r.OID || time.Now().Before(now.Until) {
		return errOwnership
	}
	if inUse(g.ctx, now.For) {
		return errCopyBusy
	}
	if e := g.verify(now.Name); e != nil || now.Companion {
		return e
	}
	return g.quiet(now)
}

// park drops a copy whose worktree stays. The env file keeps the local address: the original could be production, and
// nobody who comes back later may reach that by surprise. `lynk project ready` makes the copy again.
func (g *postgres) park(r record) error {
	if e := g.free(r); e != nil {
		return e
	}
	r = g.Copies[r.Name]
	if r.Companion {
		if e := g.hook(r, "down"); e != nil {
			return e
		}
		if e := g.quiet(r); e != nil {
			return cmp.Or(g.hook(r, "up"), e)
		}
	}
	if g.Previous == nil {
		g.Previous = map[string]record{}
	}
	g.Previous[r.Name] = record{Copy: Copy{Name: r.Name, For: r.For}, Original: r.Original, Applied: r.Applied, File: r.File}
	return g.drop(r)
}
