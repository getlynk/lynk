package task

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/site"
	"github.com/getlynk/lynk/internal/work"
)

const capability = "takes-tasks"

type hub struct {
	*node.Daemon
	db   *store.Store
	wake chan struct{}
}
type request struct {
	site.AppRequest
	By, Data string
}
type result struct {
	store.TaskInfo
	Answer json.RawMessage `json:"answer,omitempty"`
}

func Start(d *node.Daemon, db *store.Store) {
	m := &worker{Node: d.Node}
	d.Mux.HandleFunc("POST /task/local/{action}", m.serve)
	d.Own("POST", "/task/site", site.AppToken(d.Key), forward(d))
	d.Go(func(ctx context.Context) { _, _ = desk(ctx, d.Node) })
	d.Every("task receipts", time.Hour, m.clean)
	_ = d.Tell(capability, true)
	if db == nil || !d.IsHub() {
		return
	}
	h := &hub{d, db, make(chan struct{}, 1)}
	d.Mux.HandleFunc("POST /task/ask", h.serve)
	d.Go(h.schedule)
	d.Every("task history", time.Hour, func(ctx context.Context) error {
		end, e := d.BeginWrite()
		if e != nil {
			return e
		}
		defer end()
		return db.ForgetTasks(ctx, time.Now())
	})
}

// The gateway token cannot call the hub. The local daemon authenticates the
// site again and fills in who asked, without passing either key on.
func forward(d *node.Daemon) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var q site.AppRequest
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&q) != nil || q.Site == "" {
			http.NotFound(w, r)
			return
		}
		f := d.Settings()
		s, err := site.Get(f, q.Site)
		if err != nil || !site.LiveApp(d.Node, s) || s.On != q.On || q.Scope != site.AppScope(s) || !site.MayAsk(f, s, q.Ask.Task) {
			http.NotFound(w, r)
			return
		}
		var a result
		err = d.JSON(r.Context(), f.Network().Hub, "POST", "/task/ask", request{AppRequest: q, By: s.Name}, &a)
		if err != nil {
			var e *node.Failed
			if errors.As(err, &e) && e.Status < 500 {
				http.NotFound(w, r)
			} else {
				w.WriteHeader(503)
			}
			return
		}
		if !q.Get {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(202)
			out := map[string]string{"key": a.Key, "status": a.Status}
			if a.Problem != "" {
				out["problem"] = a.Problem
			}
			node.Reply(w, out)
			return
		}
		// No site or machine metadata in this answer.
		node.Reply(w, map[string]any{"key": a.Key, "thread": a.Thread, "link": a.Link, "status": a.Status, "problem": a.Problem, "answer": a.Answer})
	}
}

func authorized(f settings.Files, q request, task string) bool {
	if q.Site == "" {
		return q.Scope == ""
	}
	s, err := site.Get(f, q.Site)
	return err == nil && s.On == q.On && site.AppScope(s) == q.Scope && site.MayAsk(f, s, task)
}

func (h *hub) serve(w http.ResponseWriter, r *http.Request) {
	var q request
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 3<<20)).Decode(&q) != nil || !store.ValidWorkKey(q.Ask.Key) || q.Wait < 0 || q.Wait > 50 || q.Site != "" && q.On != r.Header.Get("X-Lynk-From") {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	var a run
	var err error
	if q.Get {
		deadline := time.Now().Add(time.Duration(q.Wait) * time.Second)
		for {
			a, err = h.db.TaskRun(ctx, q.Scope, q.Ask.Key)
			if err != nil || !a.Ended.IsZero() || time.Now().After(deadline) {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(min(time.Until(deadline), time.Second)):
			}
		}
	} else {
		a, err = h.reserve(ctx, q)
	}
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrParent) || err == nil && (!authorized(h.Settings(), q, a.Task) || q.Ask.Task != "" && q.Ask.Task != a.Task) {
		http.Error(w, "check the task and key. Continue only the last turn of the same task", 404)
		return
	}
	if err != nil {
		http.Error(w, "the hub could not check the task. Try the same key again", 503)
		return
	}
	if a.Site != "" && a.Kind == "agent" {
		s, e := site.Get(h.Settings(), a.Site)
		if e != nil || s.Public {
			http.NotFound(w, r)
			return
		}
	}
	node.Reply(w, result{a.TaskInfo, a.Answer})
}

// plain undoes the escapes that JSON gets on its way here. They make HTML up to six times as long.
func plain(data json.RawMessage) (string, error) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n"), err
}

func (h *hub) reserve(ctx context.Context, q request) (run, error) {
	ask := q.Ask
	f := h.Settings()
	if settings.GoodName(ask.Task) != nil || !authorized(f, q, ask.Task) || ask.After != "" && !store.ValidWorkKey(ask.After) {
		return run{}, store.ErrNotFound
	}
	if got, err := h.db.TaskRun(ctx, q.Scope, ask.Key); !errors.Is(err, store.ErrNotFound) {
		return got, err
	}
	t, err := f.Task(ask.Task)
	if err != nil {
		return run{}, store.ErrNotFound
	}
	t = defaults(t)
	if len(ask.Data) > 0 {
		if ask.Data[0] == '"' {
			if json.Unmarshal(ask.Data, &q.Data) != nil {
				return run{}, store.ErrNotFound
			}
		} else if q.Data, err = plain(ask.Data); err != nil {
			return run{}, store.ErrNotFound
		}
	}
	if len(q.Data) > maxData || len(ask.Say) > maxSay || len(ask.Title) > 150 || strings.ContainsAny(ask.Title, "\n\r\x00") {
		return run{}, store.ErrNotFound
	}
	a := run{TaskAttempt: attempt{TaskInfo: store.TaskInfo{Key: ask.Key, Task: ask.Task, By: q.By, Site: q.Site}, Scope: q.Scope, Kind: t.Kind, Project: t.Project, Model: t.Model}, Input: store.TaskInput{Spec: t, Say: ask.Say, Data: q.Data, Title: ask.Title}}
	refuse := func(why string) (run, error) { a.Status, a.Problem = "failed", why; return a, nil }
	if t.Paused {
		return refuse("this task is stopped. Use lynk task start " + t.Name)
	}
	if f.Network().Agents.Off {
		return refuse("agents are off. Check agents.off in network.yaml")
	}
	if err = check(f, t); err != nil {
		return refuse("check the task settings with lynk task show " + t.Name)
	}
	end, err := h.BeginWrite()
	if err != nil {
		return run{}, err
	}
	defer end()
	got, err := h.db.ReserveTask(ctx, a, ask.After)
	if errors.Is(err, store.ErrTaskLimit) {
		return refuse(err.Error())
	}
	if err == nil {
		select {
		case h.wake <- struct{}{}:
		default:
		}
	}
	return got, err
}

func (h *hub) schedule(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	active := sync.Map{}
	slots := make(chan struct{}, 12)
	cursor := 0
	for {
		if due, err := h.db.Tasks(ctx, true); err == nil && len(due) > 0 {
			// Rotate through every turn even when earlier ones are waiting on an offline machine.
		scan:
			for range due {
				cursor = (cursor + 1) % len(due)
				a := due[cursor]
				if _, busy := active.LoadOrStore(a.ID, true); busy {
					continue
				}
				select {
				case slots <- struct{}{}:
					wg.Go(func() {
						defer func() { <-slots; active.Delete(a.ID) }()
						h.advance(ctx, a)
					})
				default:
					active.Delete(a.ID)
					break scan
				}
			}
		}
		if recent, err := h.db.Tasks(ctx, false); err == nil {
			list := make([]store.TaskInfo, len(recent))
			for i, a := range recent {
				list[i] = a.TaskInfo
			}
			_ = h.Tell("tasks", list)
		}
		select {
		case <-ctx.Done():
			return
		case <-h.wake:
		case <-time.After(time.Second):
		}
	}
}

func (h *hub) advance(ctx context.Context, prev attempt) {
	end, err := h.BeginWrite()
	if err != nil {
		return
	}
	defer end()
	a, err := h.db.TaskRun(ctx, prev.Scope, prev.Key)
	if err != nil || a.ID != prev.ID || !a.Ended.IsZero() {
		return
	}
	finish := func(status, problem string) {
		a.Status, a.Problem, a.Ended = status, problem, time.Now().UTC()
		_ = h.db.UpdateTask(ctx, a)
	}
	if time.Now().After(a.Deadline) {
		finish("failed", "timed out. Check T3 before asking again")
		return
	}
	f := h.Settings()
	if !a.Dispatched {
		t, e := f.Task(a.Task)
		if e != nil || t.Paused || f.Network().Agents.Off || defaults(t).Kind != a.Kind || t.Project != a.Project {
			finish("failed", "the task changed or stopped before it started")
			return
		}
		var prefer string
		if a.Site != "" {
			s, e := site.Get(f, a.Site)
			if e != nil || site.AppScope(s) != a.Scope || !site.MayAsk(f, s, a.Task) {
				finish("failed", "the site can no longer ask for this task")
				return
			}
			prefer = s.On
		}
		placement := work.Placement{Capability: capability, Project: a.Project, Only: a.Machine, Prefer: prefer, Claude: a.Kind == "text"}
		machine, e := placement.Place(ctx, h.Daemon)
		if e != nil {
			if a.Problem == "" {
				a.Problem = "waiting for a machine with T3 Code and this task's provider"
				_ = h.db.UpdateTask(ctx, a)
			}
			return
		}
		// A restored database can be older than a receipt. Never repeat such a start.
		found, e := work.FindReceipt(ctx, h.Node, func(ctx context.Context, name string) (attempt, error) {
			var got attempt
			err := h.JSON(ctx, name, "POST", "/task/local/receipt", run{TaskAttempt: a.TaskAttempt}, &got)
			return got, err
		}, func(a attempt) string { return a.ID })
		if e != nil {
			return
		}
		if found.ID != "" {
			machine = found.Machine
		}
		if found.ID != "" && found.ID != a.ID {
			finish("unconfirmed", "a machine already has a receipt for this key. Check T3")
			return
		}
		a.Machine, a.Dispatched, a.Problem = machine, true, ""
		if err = h.db.UpdateTask(ctx, a); err != nil {
			return
		}
	}
	if !slices.Contains(f.Names("machines"), a.Machine) {
		finish("unconfirmed", "the starting machine left the network. Check T3")
		return
	}
	var next run
	timeout := min(time.Until(a.Deadline), time.Minute)
	call, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	q := run{TaskAttempt: a.TaskAttempt}
	if a.Run == "" {
		// Settings can change while the machine is away. Poll any existing
		// receipt but withhold the prompt if a new start is no longer permitted.
		now := h.Settings()
		spec, e := now.Task(a.Task)
		allowed := e == nil && !spec.Paused && !now.Network().Agents.Off && defaults(spec).Kind == a.Kind && spec.Project == a.Project
		if a.Site != "" {
			s, e := site.Get(now, a.Site)
			allowed = allowed && e == nil && site.AppScope(s) == a.Scope && site.MayAsk(now, s, a.Task)
		}
		if allowed {
			q.Input = a.Input
		}
	}
	err = h.JSON(call, a.Machine, "POST", "/task/local/step", q, &next)
	if err != nil || next.ID != a.ID {
		return
	}
	if time.Now().After(a.Deadline) {
		finish("failed", "timed out. Check T3 before asking again")
		return
	}
	a.TaskAttempt = next.TaskAttempt
	switch a.Status {
	case "done":
		if !valid(a.Input.Spec, next.Answer) {
			finish("failed", "the answer did not match the task shape. Check the thread")
			return
		}
		a.Answer = next.Answer
		finish("done", "")
	case "failed", "question", "unconfirmed":
		finish(a.Status, a.Problem)
	case "running":
		if prev != a.TaskAttempt {
			_ = h.db.UpdateTask(ctx, a)
		}
	}
}
