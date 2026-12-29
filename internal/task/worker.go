package task

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/t3"
	"github.com/getlynk/lynk/internal/work"
)

type worker struct {
	*node.Node
	locks   work.Locks
	project sync.Mutex
}

type attempt = store.TaskAttempt
type run = store.TaskRun

func (m *worker) file(a attempt) string {
	return m.Data("tasks", "receipts", fmt.Sprintf("%x.json", sha256.Sum256([]byte(a.Scope+"\x00"+a.Key))))
}

func (m *worker) serve(w http.ResponseWriter, r *http.Request) {
	var q run
	if r.Header.Get("X-Lynk-From") != m.Settings().Network().Hub {
		// Not 404: a restored hub reads that as a LYNK without tasks, and would start the same work elsewhere.
		http.Error(w, "only the hub can send tasks here", 403)
		return
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 5<<20)).Decode(&q) != nil || !store.ValidWorkKey(q.Key) {
		http.NotFound(w, r)
		return
	}
	path := m.file(q.TaskAttempt)
	lock := m.locks.For(path)
	lock.Lock()
	defer lock.Unlock()
	var a attempt
	b, err := os.ReadFile(path)
	if !os.IsNotExist(err) && (err != nil || json.Unmarshal(b, &a) != nil || a.Key != q.Key || a.Scope != q.Scope || a.Machine != m.Name) {
		http.Error(w, "check the task receipt", 500)
		return
	}
	if r.PathValue("action") == "receipt" {
		node.Reply(w, a)
		return
	}
	if q.Machine != m.Name || q.ID == "" || r.PathValue("action") != "step" {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	if a.ID != "" && a.ID != q.ID {
		http.Error(w, "another attempt has this key", 409)
		return
	}
	var out run
	switch {
	case a.ID == "" && q.Run == "":
		out.TaskAttempt, err = m.start(ctx, path, q)
	case a.ID == "":
		// The hub already knows this run. Losing a receipt cannot authorize another start.
		out, err = m.progress(ctx, q.TaskAttempt)
	case a.Status == "running":
		out, err = m.progress(ctx, a)
	default:
		out.TaskAttempt = a
	}
	if err != nil {
		http.Error(w, "check T3 and the task receipt", 503)
		return
	}
	node.Reply(w, out)
}

func (m *worker) start(ctx context.Context, path string, q run) (attempt, error) {
	a, t := q.TaskAttempt, q.Input.Spec
	failed := func(problem string) (attempt, error) {
		a.Status, a.Problem = "failed", problem
		return a, node.WriteJSON(path, a)
	}
	if t.Kind != a.Kind || t.Name != a.Task || t.Project != a.Project || t.Model != a.Model || m.Settings().Network().Agents.Off || time.Now().After(a.Deadline) {
		return failed("the task is no longer available")
	}
	var dir string
	var err error
	switch t.Kind {
	case "text":
		if t.Model == "" {
			t.Model = defaultModel
		}
		if !strings.HasPrefix(t.Model, "claudeAgent/") || t.Project != "" {
			return failed("choose a Claude model for a locked task")
		}
		if dir, err = desk(ctx, m.Node); errors.Is(err, errHooksOff) {
			return failed(err.Error())
		} else if err != nil {
			return failed("the locked desk failed its check. Check the LYNK installation")
		}
		if a.Thread != "" {
			if !t3.AtDesk(ctx, m.Node, a.Thread, dir) {
				return failed("the thread is no longer at the locked desk")
			}
		} else {
			m.project.Lock()
			err = t3.SaveProject(ctx, m.Node, t3.Project{Dir: dir, Title: "LYNK tasks"})
			m.project.Unlock()
			if err != nil {
				return failed("could not open the locked desk. Check T3 Code")
			}
		}
	case "agent":
		if dir, err = project.Folder(m.Node, t.Project); err != nil {
			return failed("the project is missing. Run lynk project sync")
		}
	default:
		return failed("choose text or agent")
	}
	schema := path + ".shape"
	if err = node.WriteFile(schema, []byte(shape(t))); err != nil {
		return failed("cannot write the answer shape. Check the disk")
	}
	defer os.Remove(schema)
	// This is the point of no return. Even a crash between the two writes
	// leaves proof that the same command may never be issued again.
	a.Status, a.Problem = "unconfirmed", "check the thread in T3 before asking again"
	if err = node.WriteJSON(path, a); err != nil {
		return a, err
	}
	if time.Now().After(a.Deadline) || ctx.Err() != nil {
		return failed("the task expired before starting")
	}
	msg := prompt(t, q.Input.Say, q.Input.Data)
	if a.Thread != "" {
		a.Run, err = t3.SendForOutput(ctx, m.Node, a.Thread, msg, schema)
	} else {
		title := "LYNK " + t.Name
		if q.Input.Title != "" {
			title += " · " + q.Input.Title
		}
		var th t3.Running
		th, err = t3.StartThread(ctx, m.Node, t3.Thread{Title: title, Prompt: msg, Dir: dir, Model: t.Model, Schema: schema, Worktree: t.Kind == "agent"})
		a.Thread, a.Link, a.Run = th.ID, th.Link, th.RunID
	}
	if err == nil && a.Run != "" {
		a.Status, a.Problem = "running", ""
	} else {
		slog.Error("T3 did not confirm a task", "task", t.Name, "error", err)
	}
	return a, node.WriteJSON(path, a)
}

func (m *worker) progress(ctx context.Context, a attempt) (run, error) {
	out := run{TaskAttempt: a}
	status, answer, err := t3.Output(ctx, m.Node, a.Thread, a.Run)
	if err != nil {
		return out, err
	}
	switch status {
	case "preparing", "queued", "starting", "running", "":
		return out, nil
	case "waiting":
		out.Status = "question"
		out.Problem = "open the thread and answer with a new key and after"
		return out, nil
	case "completed":
		if len(answer) > maxData {
			out.Status, out.Problem = "failed", "the answer was over 200 KB"
		} else {
			out.Status, out.Answer = "done", answer
		}
	default:
		out.Status, out.Problem = "failed", "the agent stopped without an answer. Check the thread"
	}
	if a.Kind == "text" {
		_ = t3.Settle(ctx, m.Node, a.Thread)
	}
	return out, nil
}

func (m *worker) clean(ctx context.Context) error {
	dir := m.Data("tasks", "receipts")
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, f := range files {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		st, e := f.Info()
		if e != nil || f.IsDir() {
			continue
		}
		age := time.Since(st.ModTime())
		if age >= 90*24*time.Hour || strings.HasSuffix(f.Name(), ".shape") && age > time.Hour {
			path := filepath.Join(dir, f.Name())
			lock := m.locks.For(path)
			lock.Lock()
			if latest, e := os.Stat(path); e == nil && os.SameFile(st, latest) {
				_ = os.Remove(path)
			}
			lock.Unlock()
		}
	}
	return nil
}
