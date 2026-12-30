package t3

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/node"
)

var owning sync.Mutex

// own is the one project in T3 for everything that LYNK starts outside the owner's checkouts.
// It never has a setup script: T3 would run it in the folders of isolated work too.
func own(ctx context.Context, n *node.Node) (Project, error) {
	owning.Lock()
	defer owning.Unlock()
	dir := n.Data("threads")
	if e := os.MkdirAll(dir, 0700); e != nil {
		return Project{}, e
	}
	if e := saveProject(ctx, n, Project{Dir: dir, Title: "Automations"}, false); e != nil {
		return Project{}, e
	}
	ps, _, e := projects(ctx, n)
	if e != nil {
		return Project{}, e
	}
	for _, p := range ps {
		if p.Dir == dir && p.Setup == "" {
			_ = oneRow(ctx, n, p) // or the next time: a message matters more than how the list looks
			return p, nil
		}
	}
	return Project{}, ErrChanged
}

// oneRow lets T3 show the projects of all machines as one: it joins those whose repositories have the same origin. This
// address leads nowhere. Nothing is kept in the repository, so threads work in the folder and not in worktrees of it.
func oneRow(ctx context.Context, n *node.Node, p Project) error {
	const origin = "https://lynk.invalid/lynk/automations"
	git := func(args ...string) (string, error) {
		b, e := exec.CommandContext(ctx, "git", append([]string{"-C", p.Dir, "-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false",
			"-c", "user.name=LYNK", "-c", "user.email=lynk@localhost"}, args...)...).Output()
		return strings.TrimSpace(string(b)), e
	}
	if _, e := os.Lstat(filepath.Join(p.Dir, ".git")); e == nil {
		if at, _ := git("config", "--local", "remote.origin.url"); at == origin {
			return nil
		}
	}
	// The origin comes last: without it, all of this runs again.
	if e := updateProject(ctx, n, p.ID, script{"defaultThreadEnvMode": "local"}); e != nil {
		return e
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "Threads that LYNK starts"}, {"config", "--local", "remote.origin.url", origin}} {
		if _, e := git(args...); e != nil {
			return e
		}
	}
	return nil
}

// InFolder prepares a thread of LYNK's own project that works in t.Dir, a folder of any repository. T3's command only takes
// worktrees of the project itself. An error here means that nothing started. The returned function starts it, once:
// after an error from that, look with Inside.
func InFolder(ctx context.Context, n *node.Node, t Thread, id string) (func() (Running, error), error) {
	p, e := own(ctx, n)
	if e != nil {
		return nil, e
	}
	model, e := choice(ctx, n, p, t.Model)
	if e != nil {
		return nil, e
	}
	conn, e := dial(ctx, n, "orchestration:operate")
	if e != nil {
		return nil, e
	}
	return func() (Running, error) {
		defer conn.Close()
		b, e := ask(conn, "orchestration.launchThread", script{"commandId": "lynk-" + id, "projectId": p.ID, "title": t.Title,
			"modelSelection": model, "runtimeMode": "full-access", "interactionMode": "default",
			"workspaceStrategy": script{"type": "existing_worktree", "worktreePath": t.Dir},
			"initialMessage":    script{"text": t.Prompt, "attachments": []any{}}})
		if e != nil {
			return Running{}, e
		}
		var x struct {
			ThreadID   string
			Projection struct{ Thread struct{ WorktreePath string } }
		}
		if json.Unmarshal(b, &x) != nil || x.ThreadID == "" || x.Projection.Thread.WorktreePath != t.Dir {
			return Running{}, ErrChanged
		}
		return Running{ID: x.ThreadID, Title: t.Title, Dir: t.Dir, Link: threadLink(environment(n), x.ThreadID), Since: time.Now()}, nil
	}, nil
}

// choice is what T3's command would take: the given model, the project's, or the person's default.
func choice(ctx context.Context, n *node.Node, p Project, model string) (any, error) {
	if model != "" {
		provider, name, ok := strings.Cut(model, "/")
		if !ok || provider == "" || name == "" {
			return nil, errors.New("use PROVIDER/MODEL")
		}
		return script{"instanceId": provider, "model": name}, nil
	}
	var chosen sql.NullString
	e := read(ctx, n, map[string]string{"projection_projects": "project_id,default_model_selection_json"},
		"SELECT default_model_selection_json FROM projection_projects WHERE project_id=?", func(r *sql.Rows) error { return r.Scan(&chosen) }, p.ID)
	if e != nil {
		return nil, e
	}
	if chosen.String != "" && chosen.String != "null" {
		return json.RawMessage(chosen.String), nil
	}
	var settings struct{ DefaultModelSelection script }
	if b, e := os.ReadFile(data(n, "settings.json")); e == nil && json.Unmarshal(b, &settings) == nil && settings.DefaultModelSelection != nil {
		return settings.DefaultModelSelection, nil
	}
	return nil, errors.New("T3 Code has no default model. Give one with --model PROVIDER/MODEL")
}

// Inside lists the threads that work in this folder or below it. Busy also counts subagents: one can work here for a thread
// from elsewhere, and one without a folder of its own works where its first thread does, even if that was deleted.
func Inside(ctx context.Context, n *node.Node, dir string) (out []Running, busy bool, err error) {
	dir = filepath.Clean(dir)
	within := func(path string) bool { return path == dir || strings.HasPrefix(path, dir+"/") }
	err = read(ctx, n, map[string]string{threads: "thread_id,payload_json,deleted_at", runs: "thread_id,status"},
		`SELECT t.thread_id,coalesce(json_extract(t.payload_json,'$.worktreePath'),''),coalesce(json_extract(f.payload_json,'$.worktreePath'),''),
t.deleted_at IS NULL AND coalesce(json_extract(t.payload_json,'$.lineage.relationshipToParent'),'')!='subagent',
EXISTS(SELECT 1 FROM orchestration_v2_projection_runs r WHERE r.thread_id=t.thread_id AND coalesce(r.status,'') NOT IN `+over+`)
FROM orchestration_v2_projection_threads t
LEFT JOIN orchestration_v2_projection_threads f ON f.thread_id=json_extract(t.payload_json,'$.lineage.rootThreadId')`, func(r *sql.Rows) error {
			var x Running
			var first string
			var listed, works bool
			if e := r.Scan(&x.ID, &x.Dir, &first, &listed, &works); e != nil {
				return e
			}
			busy = busy || works && (within(x.Dir) || within(first))
			if listed && within(x.Dir) {
				x.Link = threadLink(environment(n), x.ID)
				out = append(out, x)
			}
			return nil
		})
	return
}

// Delete removes one thread. Its folder stays.
func Delete(ctx context.Context, n *node.Node, id string) error {
	conn, e := dial(ctx, n, "orchestration:operate")
	if e != nil {
		return e
	}
	defer conn.Close()
	_, e = ask(conn, "orchestration.dispatchCommand", script{"type": "thread.delete", "commandId": rand.Text(), "threadId": id})
	return e
}

// OpenDesk registers the locked folder of text tasks. It has to be a project of its own: a thread that lost its folder would
// otherwise work unlocked. Nobody works there by hand, so the person's list does not show it. Its threads do show, under the same name as the rest.
func OpenDesk(ctx context.Context, n *node.Node, dir string) error {
	if e := saveProject(ctx, n, Project{Dir: dir, Title: "Automations"}, false); e != nil {
		return e
	}
	_ = tidy(ctx, n) // or within the hour
	return nil
}

// tidy keeps folders of LYNK out of the person's list of projects: the desk, and older isolated work, once it
// is over. An archived project keeps its threads and still takes new ones.
func tidy(ctx context.Context, n *node.Node) error {
	open := map[string]string{}
	e := read(ctx, n, map[string]string{"projection_projects": "project_id,workspace_root,archived_at,deleted_at"},
		"SELECT project_id,workspace_root FROM projection_projects WHERE archived_at IS NULL AND deleted_at IS NULL", func(r *sql.Rows) error {
			var id, dir string
			if e := r.Scan(&id, &dir); e != nil {
				return e
			}
			if dir == n.Data("tasks", "desk") || filepath.Base(dir) == "source" && filepath.Dir(filepath.Dir(dir)) == n.Data("work") {
				open[id] = dir
			}
			return nil
		})
	if errors.Is(e, ErrNone) {
		return nil
	}
	for id, dir := range open {
		if busy, err := ProjectBusy(ctx, n, dir); err != nil || busy && dir != n.Data("tasks", "desk") {
			e = errors.Join(e, err)
			continue
		}
		e = errors.Join(e, updateProject(ctx, n, id, script{"archived": true}))
	}
	return e
}
