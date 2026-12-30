package t3

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/node"
	_ "modernc.org/sqlite"
)

const threads = "orchestration_v2_projection_threads"
const runs = "orchestration_v2_projection_runs"
const over = "('completed','failed','cancelled','canceled','interrupted','rolled_back','stopped')"

func data(n *node.Node, file string) string { return filepath.Join(n.Home, ".t3/userdata", file) }
func environment(n *node.Node) string {
	b, _ := os.ReadFile(data(n, "environment-id"))
	return strings.TrimSpace(string(b))
}

// Use the same read transaction for the schema check and the query.
func read(ctx context.Context, n *node.Node, need map[string]string, q string, each func(*sql.Rows) error, args ...any) error {
	path := data(n, "statev2.sqlite")
	if _, err := os.Stat(path); err != nil {
		return ErrNone
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(2500)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for table, cols := range need {
		r, err := tx.QueryContext(ctx, "SELECT "+cols+" FROM "+table+" LIMIT 0")
		if err != nil {
			return ErrChanged
		}
		r.Close()
	}
	r, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer r.Close()
	for r.Next() {
		if err := each(r); err != nil {
			return ErrChanged
		}
	}
	if r.Err() != nil {
		return ErrChanged
	}
	return nil
}

type script = map[string]any

func projects(ctx context.Context, n *node.Node) ([]Project, map[string][]script, error) {
	var out []Project
	scripts := map[string][]script{}
	cols := "project_id,title,workspace_root,scripts_json,auto_pull"
	err := read(ctx, n, map[string]string{"projection_projects": cols + ",deleted_at"}, "SELECT "+cols+" FROM projection_projects WHERE deleted_at IS NULL", func(r *sql.Rows) error {
		var p Project
		var raw string
		var list []script
		if r.Scan(&p.ID, &p.Title, &p.Dir, &raw, &p.AutoPull) != nil || json.Unmarshal([]byte(raw), &list) != nil {
			return ErrChanged
		}
		for _, s := range list {
			if s["runOnWorktreeCreate"] == true {
				p.Setup, _ = s["command"].(string)
				break
			}
		}
		scripts[p.ID] = list
		out = append(out, p)
		return nil
	})
	return out, scripts, err
}

func Projects(ctx context.Context, n *node.Node) ([]Project, error) {
	p, _, e := projects(ctx, n)
	return p, e
}

func Threads(ctx context.Context, n *node.Node) ([]Running, error) {
	var out []Running
	env := environment(n)
	err := read(ctx, n, map[string]string{threads: "thread_id,title,payload_json,project_id,deleted_at", runs: "thread_id,status,requested_at", "projection_projects": "project_id,workspace_root"}, `SELECT t.thread_id,t.title,r.requested_at,coalesce(json_extract(t.payload_json,'$.worktreePath'),p.workspace_root,'')
FROM orchestration_v2_projection_runs r JOIN orchestration_v2_projection_threads t USING(thread_id)
LEFT JOIN projection_projects p ON t.project_id=p.project_id
WHERE r.status IN ('preparing','queued','starting','running','waiting') AND t.deleted_at IS NULL
AND coalesce(json_extract(t.payload_json,'$.lineage.relationshipToParent'),'')!='subagent' ORDER BY r.requested_at DESC`, func(r *sql.Rows) error {
		var x Running
		var at string
		if r.Scan(&x.ID, &x.Title, &at, &x.Dir) != nil {
			return ErrChanged
		}
		var err error
		x.Since, err = time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return err
		}
		x.Link = threadLink(env, x.ID)
		out = append(out, x)
		return nil
	})
	return out, err
}

// LatestRun returns only completion state and the worktree T3 assigned. No messages or logs.
func LatestRun(ctx context.Context, n *node.Node, id string) (status, dir string, err error) {
	err = read(ctx, n, map[string]string{threads: "thread_id,payload_json,deleted_at", runs: "thread_id,status,requested_at"},
		`SELECT t.thread_id,r.status,coalesce(json_extract(t.payload_json,'$.worktreePath'),'')
FROM orchestration_v2_projection_runs r JOIN orchestration_v2_projection_threads t USING(thread_id)
WHERE t.thread_id=? AND t.deleted_at IS NULL ORDER BY r.requested_at DESC LIMIT 1`, func(rows *sql.Rows) error {
			var thread string
			return rows.Scan(&thread, &status, &dir)
		}, id)
	return
}

func Worktrees(ctx context.Context, n *node.Node) (map[string]bool, error) {
	out := map[string]bool{}
	err := read(ctx, n, map[string]string{threads: "payload_json,archived_at,deleted_at"}, "SELECT payload_json,archived_at IS NULL AND deleted_at IS NULL FROM "+threads, func(r *sql.Rows) error {
		var raw string
		var open bool
		var x struct {
			WorktreePath               *string
			SettledOverride, SettledAt string
		}
		if r.Scan(&raw, &open) != nil || json.Unmarshal([]byte(raw), &x) != nil || !strings.Contains(raw, `"worktreePath"`) {
			return ErrChanged
		}
		if x.WorktreePath != nil && *x.WorktreePath != "" {
			path := *x.WorktreePath
			out[path] = out[path] || open && (x.SettledOverride != "settled" || x.SettledAt == "")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Used lists the worktrees where an agent works, or got something to do since then. A subagent often has no folder of its
// own and works where its first thread does. An unfamiliar run state counts as work.
func Used(ctx context.Context, n *node.Node, since time.Time) ([]string, error) {
	var out []string
	err := read(ctx, n, map[string]string{threads: "thread_id,payload_json", runs: "thread_id,status,requested_at"}, `SELECT DISTINCT coalesce(json_extract(t.payload_json,'$.worktreePath'),''),coalesce(json_extract(f.payload_json,'$.worktreePath'),'')
FROM orchestration_v2_projection_runs r JOIN orchestration_v2_projection_threads t USING(thread_id)
LEFT JOIN orchestration_v2_projection_threads f ON f.thread_id=json_extract(t.payload_json,'$.lineage.rootThreadId')
WHERE coalesce(r.status,'') NOT IN `+over+` OR coalesce(julianday(r.requested_at)>=julianday(?),1)`, func(r *sql.Rows) error {
		var own, first string
		if r.Scan(&own, &first) != nil {
			return ErrChanged
		}
		for _, dir := range []string{own, first} {
			if dir != "" {
				out = append(out, dir)
			}
		}
		return nil
	}, since.UTC().Format(time.RFC3339Nano))
	return out, err
}

// First is the thread a person sees for this one: subagents work for the thread that started them.
func First(ctx context.Context, n *node.Node, id string) (Running, error) {
	x := Running{ID: id}
	err := read(ctx, n, map[string]string{threads: "thread_id,title,payload_json"}, `SELECT f.thread_id,f.title FROM orchestration_v2_projection_threads t
JOIN orchestration_v2_projection_threads f ON f.thread_id=coalesce(json_extract(t.payload_json,'$.lineage.rootThreadId'),t.thread_id) WHERE t.thread_id=?`,
		func(r *sql.Rows) error { return r.Scan(&x.ID, &x.Title) }, id)
	x.Link = threadLink(environment(n), x.ID)
	return x, err
}

const subagents = "orchestration_v2_projection_subagents"

// family is a thread with its subagents, idle when none of them works. One on another machine has no thread here.
const family = `(SELECT thread_id FROM ` + threads + ` WHERE coalesce(json_extract(payload_json,'$.lineage.rootThreadId'),thread_id)=t.thread_id)`
const idle = ` NOT EXISTS (SELECT 1 FROM ` + runs + ` WHERE coalesce(status,'') NOT IN ` + over + ` AND thread_id IN ` + family + `)
AND NOT EXISTS (SELECT 1 FROM ` + subagents + ` WHERE completed_at IS NULL AND coalesce(status,'') NOT IN ` + over + ` AND thread_id IN ` + family + `)`

// Finished says when a thread was settled, archived or deleted, or when its work was merged. It has no time for one
// that T3 does not know, or where somebody still works.
func Finished(ctx context.Context, n *node.Node, id string) (at time.Time, err error) {
	need := map[string]string{threads: "thread_id,payload_json,archived_at,deleted_at", runs: "thread_id,status,requested_at,completed_at", subagents: "thread_id,status,completed_at"}
	each := func(r *sql.Rows) error {
		var text string
		if err := r.Scan(&text); err != nil {
			return err
		}
		at, err = time.Parse(time.RFC3339Nano, text)
		return err
	}
	err = read(ctx, n, need, `SELECT coalesce(t.deleted_at,t.archived_at,json_extract(t.payload_json,'$.settledAt'))
FROM orchestration_v2_projection_threads t WHERE t.thread_id=?
AND (t.deleted_at IS NOT NULL OR t.archived_at IS NOT NULL OR json_extract(t.payload_json,'$.settledOverride')='settled' AND json_extract(t.payload_json,'$.settledAt') IS NOT NULL)
AND `+idle, each, id)
	if err != nil || !at.IsZero() {
		return at, err
	}
	// Merged: every pull request of the thread is closed and one of them merged. Who went on after that, or opened the
	// thread again, is not finished. The run that merged it may still have checked something, so its end counts.
	err = read(ctx, n, need, `SELECT max(done,coalesce((SELECT max(completed_at) FROM `+runs+` WHERE thread_id IN `+family+`),'')) FROM
(SELECT t.thread_id, t.payload_json, max(coalesce(json_extract(p.value,'$.snapshot.mergedAt'),json_extract(p.value,'$.snapshot.closedAt'))) done
FROM `+threads+` t, json_each(t.payload_json,'$.pullRequests') p WHERE t.thread_id=? GROUP BY t.thread_id
HAVING count(*)=count(CASE WHEN json_extract(p.value,'$.snapshot.state') IN ('merged','closed') THEN coalesce(json_extract(p.value,'$.snapshot.mergedAt'),json_extract(p.value,'$.snapshot.closedAt')) END)
AND count(json_extract(p.value,'$.snapshot.mergedAt'))>0) t
WHERE coalesce(json_extract(payload_json,'$.settledOverride'),'')<>'active' AND coalesce(json_extract(payload_json,'$.unsettledAt'),'')<=done
AND NOT EXISTS (SELECT 1 FROM `+runs+` WHERE requested_at>done AND thread_id IN `+family+`) AND `+idle, each, id)
	return at, err
}

func Linked(ctx context.Context, n *node.Node) (map[string]bool, error) {
	out := map[string]bool{}
	ms := n.Settings().Machines()
	err := read(ctx, n, map[string]string{"peer_environment_links": "environment_id,expires_at"}, "SELECT environment_id FROM peer_environment_links WHERE expires_at IS NULL OR julianday(expires_at)>julianday('now')", func(r *sql.Rows) error {
		var id string
		if r.Scan(&id) != nil || id == "" {
			return errors.New("missing environment")
		}
		for _, m := range ms {
			if m.T3 == id {
				out[m.Name] = true
			}
		}
		return nil
	})
	return out, err
}

func removedProject(ctx context.Context, n *node.Node, dir string) (bool, error) {
	removed := false
	err := read(ctx, n, map[string]string{"projection_projects": "workspace_root,deleted_at"}, "SELECT workspace_root FROM projection_projects WHERE deleted_at IS NOT NULL", func(r *sql.Rows) error {
		var root sql.NullString
		if r.Scan(&root) != nil {
			return ErrChanged
		}
		if root.Valid && filepath.Clean(root.String) == filepath.Clean(dir) {
			removed = true
		}
		return nil
	})
	return removed, err
}

// ProjectBusy also sees runs that did not come from LYNK, including subagents.
// An unfamiliar run state is not permission to remove a project.
func ProjectBusy(ctx context.Context, n *node.Node, dir string) (bool, error) {
	busy := false
	err := read(ctx, n, map[string]string{threads: "thread_id,project_id", runs: "thread_id,status", "projection_projects": "project_id,workspace_root"},
		`SELECT 1 FROM orchestration_v2_projection_runs r JOIN orchestration_v2_projection_threads t USING(thread_id)
 JOIN projection_projects p ON t.project_id=p.project_id
 WHERE p.workspace_root=? AND coalesce(r.status,'') NOT IN `+over+` LIMIT 1`,
		func(r *sql.Rows) error { busy = true; return nil }, dir)
	return busy, err
}

// InProject reports whether T3 can start a thread in dir.
func InProject(ctx context.Context, n *node.Node, dir string) (bool, error) {
	if !filepath.IsAbs(dir) {
		return false, nil
	}
	list, _, err := projects(ctx, n)
	if err != nil {
		return false, err
	}
	for _, p := range list {
		if rel, err := filepath.Rel(p.Dir, dir); err == nil && (rel == "." || filepath.IsLocal(rel)) {
			return true, nil
		}
	}
	return false, nil
}
