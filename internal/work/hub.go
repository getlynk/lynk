package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/project"
)

type hub struct {
	*node.Daemon
	db *store.Store
	// Removal must not race a new work being based on the repository.
	repos  sync.RWMutex
	report sync.Mutex
}

type request struct {
	Key, Project, Base, From, Model, On, Then, Title, By, Prompt string
	Isolated                                                     bool
}

type answer struct {
	Work     Work
	Created  bool
	Attempts []Work
	List     Told
	Away     bool
}

// takesWork is the part that a LYNK from before work does not tell.
const takesWork = "takes-work"

// Start runs on every machine. The store is nil where the hub is not.
func Start(d *node.Daemon, s *store.Store) {
	m := worker{Node: d.Node}
	d.Mux.HandleFunc("POST /work/local/{action}", m.serve)
	_ = d.Tell(takesWork, true)
	if s == nil || !d.IsHub() {
		return
	}
	h := &hub{Daemon: d, db: s}
	d.Mux.HandleFunc("POST /work/{action}", h.serve)
	d.Every("work", time.Minute, h.check)
}

func (h *hub) list(ctx context.Context, limit int) (Told, error) {
	items, err := h.db.ListWork(ctx, limit)
	out := make(Told, len(items))
	for i, a := range items {
		out[i] = a.Work
	}
	return out, err
}

func (h *hub) tell(ctx context.Context) error {
	h.report.Lock()
	defer h.report.Unlock()
	list, err := h.list(ctx, 200)
	if err != nil {
		return err
	}
	return h.Tell("work", list)
}

func (h *hub) serve(w http.ResponseWriter, r *http.Request) {
	var q request
	verb := r.PathValue("action")
	if json.NewDecoder(r.Body).Decode(&q) != nil || verb != "list" && !store.ValidWorkKey(q.Key) {
		http.Error(w, "use 1 to 128 letters, digits or . _ / - for the key", 400)
		return
	}
	ctx := r.Context()
	var out answer
	var err error
	switch verb {
	case "list":
		out.List, err = h.list(ctx, -1)
	case "show":
		out, err = h.show(ctx, q.Key)
	case "add", "retry", "rm":
		end, e := h.BeginWrite()
		if e != nil {
			node.Reject(w, e, 503)
			return
		}
		defer end()
		if verb == "rm" {
			out.Work, err = h.remove(ctx, q.Key, "")
		} else {
			out, err = h.launch(ctx, q, verb == "retry")
		}
		if err == nil {
			err = h.tell(ctx)
		}
	default:
		http.NotFound(w, r)
		return
	}
	if errors.Is(err, store.ErrWorkLimit) {
		node.Reject(w, &node.Problem{Code: "daily_limit", Later: true, Text: err.Error()}, 429)
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		node.Reject(w, node.Fix("work_missing", "no such work", "lynk work list", false), 404)
		return
	}
	if err != nil {
		if errors.Is(err, store.ErrWorkChanged) {
			err = node.Fix("work_changed", err.Error(), "lynk work show "+q.Key, false)
		}
		node.Reject(w, err, 400)
		return
	}
	node.Reply(w, out)
}

func (h *hub) place(ctx context.Context, a attempt) (string, error) {
	p := Placement{Capability: takesWork, Only: a.Machine}
	if a.SourceRoot == "" {
		p.Project = a.Project
	}
	return p.Place(ctx, h.Daemon)
}

type Placement struct {
	Capability, Project, Only, Prefer string
	Claude                            bool
}

// Place checks support before choosing a machine. A continuation must stay on its machine.
func (p Placement) Place(ctx context.Context, h *node.Daemon) (string, error) {
	need := machine.Need{Group: "heavy", Only: p.Only, Unfit: map[string]string{}}
	looks := h.Looks()
	for _, m := range h.Settings().Machines() {
		var facts machine.Facts
		var projects project.Projects
		var takes bool
		l := looks[m.Name]
		l.Part("projects", &projects)
		co, ok := projects[p.Project]
		switch {
		case m.Groups["heavy"] == "deny":
			need.Unfit[m.Name] = "heavy work turned off"
		case !l.Part("machine", &facts) || !facts.T3.Running:
			need.Unfit[m.Name] = "T3 Code is not running"
		case !l.Part(p.Capability, &takes) || !takes:
			need.Unfit[m.Name] = "its LYNK is too old. Run lynk admin update there"
		case p.Claude && facts.T3.Agents["claude"] != "ready" && facts.T3.Agents["claudeAgent"] != "ready":
			need.Unfit[m.Name] = "Claude is not ready"
		case p.Project != "" && (!ok || co.Problem != ""):
			need.Unfit[m.Name] = "project not ready"
		}
	}
	if p.Prefer != "" && p.Only == "" {
		local := need
		local.Group = ""
		local.Only = p.Prefer
		if choice, e := machine.Place(ctx, h.Node, local); e == nil {
			return choice.Machine, nil
		}
	}
	choice, err := machine.Place(ctx, h.Node, need)
	if err != nil {
		// A network of laptops can still run work. Keep explicit heavy denials.
		need.Group = ""
		choice, err = machine.Place(ctx, h.Node, need)
	}
	return choice.Machine, err
}

func (h *hub) local(ctx context.Context, action string, q task) (attempt, error) {
	var a attempt
	timeout := 15 * time.Second
	if action == "start" || action == "resolve" {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := h.JSON(ctx, q.Attempt.Machine, "POST", "/work/local/"+action, q, &a)
	return a, err
}

// Search even peers that have not yet sent a look after a hub restore.
func (h *hub) find(ctx context.Context, key string) (attempt, error) {
	return FindReceipt(ctx, h.Node, func(ctx context.Context, name string) (attempt, error) {
		return h.local(ctx, "receipt", task{Attempt: attempt{Work: Work{Key: key, Machine: name}}})
	}, func(a attempt) string { return a.ID })
}

// FindReceipt checks for starts missing from a restored hub before spending another allowance.
func FindReceipt[T any](ctx context.Context, n *node.Node, load func(context.Context, string) (T, error), id func(T) string) (T, error) {
	type reply struct {
		a   T
		err error
	}
	names := n.Settings().Names("machines")
	ch := make(chan reply, len(names))
	for _, name := range names {
		go func() {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			a, err := load(ctx, name)
			ch <- reply{a, err}
		}()
	}
	var found, zero T
	for range names {
		r := <-ch
		if r.err != nil {
			var failed *node.Failed
			older := errors.As(r.err, &failed) && failed.Status == 404 // a LYNK from before work
			if older || errors.Is(r.err, node.ErrAway) || errors.Is(r.err, context.DeadlineExceeded) {
				continue
			}
			return zero, r.err
		}
		if id(r.a) != "" {
			if id(found) != "" && id(found) != id(r.a) {
				return zero, errors.New("more than one machine has a receipt for this key. Check their threads")
			}
			found = r.a
		}
	}
	return found, ctx.Err()
}

// last is the last attempt that reached the machine, "" if none did. After a restore from a backup the machine can know
// a later one than the hub. The hub takes that over, and the person looks again.
func (h *hub) last(ctx context.Context, action string, a attempt) (string, error) {
	got, err := h.local(ctx, action, task{Attempt: attempt{Work: Work{Key: a.Key, Machine: a.Machine}}})
	if err != nil || got.ID == "" || got.ID == a.ID {
		return got.ID, err
	}
	history, err := h.db.WorkHistory(ctx, a.Key)
	if err != nil || slices.ContainsFunc(history, func(v attempt) bool { return v.ID == got.ID }) {
		return got.ID, err
	}
	if err = h.db.AdoptWork(ctx, got); err != nil {
		return "", err
	}
	return "", store.ErrWorkChanged
}

func (h *hub) existing(ctx context.Context, q request, a attempt) (answer, error) {
	if q.Project != a.Project {
		return answer{}, errors.New("this key already belongs to another project")
	}
	if q.Base != "" && q.Base != a.Base && q.Base != a.Ref {
		other, err := h.local(ctx, "resolve", task{Attempt: attempt{Work: a.Work, Ref: q.Base}})
		if err != nil || other.Base != a.Base {
			return answer{}, errors.New("this key already has another base")
		}
	}
	return answer{Work: a.Work}, nil
}

func (h *hub) plan(ctx context.Context, q request) (attempt, error) {
	a := attempt{Work: Work{Key: q.Key, Project: q.Project, Machine: q.On, Model: q.Model, Isolated: q.Isolated, Then: q.Then, By: q.By}, Ref: q.Base, Title: q.Title, From: q.From}
	if q.Project == "" || strings.TrimSpace(q.Prompt) == "" {
		return a, errors.New("give a project and a prompt")
	}
	if q.Model != "" {
		p, m, ok := strings.Cut(q.Model, "/")
		if !ok || p == "" || m == "" {
			return a, errors.New("use PROVIDER/MODEL")
		}
	}
	if a.Title == "" {
		a.Title = q.Key
	}
	if a.Then != "" {
		dest, err := h.Settings().Hook(a.Then)
		if err != nil {
			return a, err
		}
		a.HookID = dest.ID
	}
	if q.From != "" {
		if q.Base != "" || !store.ValidWorkKey(q.From) {
			return a, errors.New("use --from KEY or --base REF")
		}
		parent, err := h.db.Work(ctx, q.From)
		if err != nil {
			return a, err
		}
		if parent.Project != q.Project || q.On != "" && q.On != parent.Machine {
			return a, errors.New("use the same project and machine as the earlier work")
		}
		result, err := h.local(ctx, "progress", task{Attempt: parent})
		if err != nil {
			return a, err
		}
		if result.Commit == "" {
			return a, errors.New("the earlier work needs a clean worktree with a commit past its base")
		}
		a.Base, a.Machine, a.SourceRoot, a.Since = result.Commit, parent.Machine, parent.Root, parent.Base
	}
	var err error
	a.Machine, err = h.place(ctx, a)
	if err != nil {
		return a, err
	}
	if a.Base == "" {
		resolved, err := h.local(ctx, "resolve", task{Attempt: a})
		if err != nil {
			return a, err
		}
		a.Base = resolved.Base
		if a.Ref == "" {
			a.Ref = "HEAD"
		}
	}
	if a.Isolated {
		a.Root = a.Key
	} else if a.SourceRoot != "" {
		a.Root, a.Isolated = a.SourceRoot, true
	}
	return a, nil
}

func (h *hub) launch(ctx context.Context, q request, retry bool) (answer, error) {
	h.repos.RLock()
	defer h.repos.RUnlock()
	agents := h.Settings().Network().Agents
	if agents.Off {
		return answer{}, errors.New("agents are off. Check agents.off in network.yaml")
	}
	a, err := h.db.Work(ctx, q.Key)
	var previous, there string // the attempt before, for the hub and for the machine
	switch {
	case retry:
		if err != nil {
			return answer{}, err
		}
		previous = a.ID
		if there, err = h.last(ctx, "retry", a); err != nil {
			return answer{}, err
		}
		if there == "" {
			return answer{}, node.Fix("work_missing", fmt.Sprintf("this work never reached %s, so its prompt is not there. Use lynk work rm %s, then add it again", a.Machine, a.Key), "lynk work rm "+a.Key, true)
		}
	case err == nil:
		return h.existing(ctx, q, a)
	case !errors.Is(err, store.ErrNotFound):
		return answer{}, err
	default:
		a, err = h.find(ctx, q.Key)
		if err != nil {
			return answer{}, err
		}
		if a.ID == "" {
			a, err = h.plan(ctx, q)
			if err != nil {
				return answer{}, err
			}
		}
	}
	a, created, err := h.db.ReserveWork(ctx, a, previous, agents.WorkADay)
	if err != nil {
		return answer{}, err
	}
	if !created {
		return h.existing(ctx, q, a)
	}

	// Once reserved, finish recording the answer even if the command disconnects.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer cancel()
	started, err := h.local(ctx, "start", task{Attempt: a, Previous: there, Prompt: q.Prompt})
	if err != nil || started.ID != a.ID {
		started, err = h.local(ctx, "receipt", task{Attempt: a})
	}
	if err != nil || started.ID != a.ID {
		a.Status = "unconfirmed"
	} else {
		a = started
	}
	return answer{Work: a.Work, Created: true}, h.db.UpdateWork(ctx, a)
}

func (h *hub) show(ctx context.Context, key string) (answer, error) {
	history, err := h.db.WorkHistory(ctx, key)
	if err != nil {
		return answer{}, err
	}
	if len(history) == 0 {
		return answer{}, store.ErrNotFound
	}
	a, err := h.local(ctx, "progress", task{Attempt: history[0]})
	if err != nil {
		a = history[0]
		a.Commit = ""
	}
	out := answer{Work: a.Work, Away: err != nil}
	history[0] = a
	for _, item := range history {
		out.Attempts = append(out.Attempts, item.Work)
	}
	return out, nil
}

// has is false once the machine left the network. What it had went with it.
func (h *hub) has(machine string) bool {
	return slices.Contains(h.Settings().Names("machines"), machine)
}

func (h *hub) remove(ctx context.Context, key, expected string) (Work, error) {
	h.repos.Lock()
	defer h.repos.Unlock()
	a, err := h.db.Work(ctx, key)
	if err != nil {
		return Work{}, err
	}
	if expected != "" && a.ID != expected {
		return Work{}, store.ErrWorkChanged
	}
	if h.has(a.Machine) {
		there := a
		if there.ID, err = h.last(ctx, "receipt", a); err != nil {
			return Work{}, err
		}
		if there.ID == "" {
			there.ID = a.ID
		}
		if _, err = h.local(ctx, "remove", task{Attempt: there}); err != nil {
			return Work{}, err
		}
	}
	return a.Work, h.db.RemoveWork(ctx, key, a.ID)
}
