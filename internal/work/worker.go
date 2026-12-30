package work

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/t3"
)

type attempt = store.WorkAttempt

type worker struct {
	*node.Node
	locks Locks
}

// Locks serialize starts and changes to the same receipt.
type Locks [32]sync.Mutex

func (l *Locks) For(key string) *sync.Mutex { return &l[sha256.Sum256([]byte(key))[0]%32] }

type task struct {
	Attempt  attempt
	Prompt   string
	Previous string
}

type receipt struct {
	Attempts []attempt
}

func (r receipt) find(id string) attempt {
	for i := len(r.Attempts) - 1; i >= 0; i-- {
		if id == "" || r.Attempts[i].ID == id {
			return r.Attempts[i]
		}
	}
	return attempt{}
}

func (m *worker) load(key string) (receipt, error) {
	var r receipt
	b, err := os.ReadFile(workDir(m.Node, key, "receipt.json"))
	if os.IsNotExist(err) {
		return r, nil
	}
	if err != nil || json.Unmarshal(b, &r) != nil || r.find("").Key != key {
		return receipt{}, errors.New("could not read the work receipt. Check it before starting another thread")
	}
	return r, nil
}

func (m *worker) serve(w http.ResponseWriter, r *http.Request) {
	var q task
	if json.NewDecoder(r.Body).Decode(&q) != nil || !store.ValidWorkKey(q.Attempt.Key) {
		http.Error(w, "invalid work request", 400)
		return
	}
	a := q.Attempt
	ctx := r.Context()
	var err error
	switch r.PathValue("action") {
	case "receipt", "retry":
		var rec receipt
		rec, err = m.load(a.Key)
		if err == nil {
			a = rec.find(a.ID)
			if r.PathValue("action") == "retry" && a.ID != "" {
				if _, e := os.Stat(workDir(m.Node, a.Key, "prompt")); e != nil {
					err = errors.New("the prompt for this work is missing")
				}
			}
		}
	case "progress":
		a, err = m.progress(ctx, a)
	case "resolve", "start", "remove":
		// Resolve comes before the hub reserves the work: a machine that still follows another hub says so in time.
		if r.Header.Get("X-Lynk-From") != m.Settings().Network().Hub || a.Machine != m.Name || a.ID == "" && r.PathValue("action") != "resolve" {
			http.Error(w, "only the hub can send work here", 403)
			return
		}
		if r.PathValue("action") == "resolve" {
			a.Base, err = resolve(ctx, m.Node, a.Project, a.Ref)
			break
		}
		lock := m.locks.For(a.Key)
		lock.Lock()
		defer lock.Unlock()
		if r.PathValue("action") == "start" {
			a, err = m.start(ctx, q)
		} else {
			err = m.remove(ctx, a)
		}
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		node.Reject(w, err, 400)
		return
	}
	node.Reply(w, a)
}

func (m *worker) start(ctx context.Context, q task) (attempt, error) {
	a := q.Attempt
	rec, err := m.load(a.Key)
	if err != nil {
		return a, err
	}
	if seen := rec.find(a.ID); seen.ID != "" {
		return seen, nil
	}
	if rec.find("").ID != q.Previous {
		return a, store.ErrWorkChanged
	}
	// The retry prompt stays with the receipt, private to this account. It is never sent back.
	prompt := workDir(m.Node, a.Key, "prompt")
	if q.Previous == "" {
		if err = node.WriteFile(prompt, []byte(q.Prompt)); err != nil {
			return a, err
		}
	} else {
		b, err := os.ReadFile(prompt)
		if err != nil {
			return a, errors.New("cannot read the prompt for this retry")
		}
		q.Prompt = string(b)
	}
	a.Status = "unconfirmed"
	rec.Attempts = append(rec.Attempts, a)
	save := func() error {
		rec.Attempts[len(rec.Attempts)-1] = a
		return node.WriteJSON(workDir(m.Node, a.Key, "receipt.json"), rec)
	}
	if err = save(); err != nil {
		return a, err
	}
	dir, err := repository(ctx, m.Node, a)
	thread := t3.Thread{Dir: dir, Worktree: true, Base: a.Base, Title: a.Title, Model: a.Model, Prompt: q.Prompt}
	launch := func() (t3.Running, error) { return t3.StartThread(ctx, m.Node, thread) }
	if err == nil && a.Root != "" {
		if thread.Dir, err = tree(ctx, m.Node, dir, a); err == nil {
			launch, err = t3.InFolder(ctx, m.Node, thread, a.ID)
		}
		// With the folder in the receipt the thread can be found even if the answer is lost.
		if err == nil {
			a.Dir = thread.Dir
			err = save()
		}
	}
	if err != nil {
		a.Status, a.Ended, a.Problem = "failed", time.Now().UTC(), line(err)
		return a, save()
	}
	started, err := launch()
	if err != nil {
		// Neither stderr nor a matching title proves whether a thread started.
		a.Problem = line(err)
		return a, save()
	}
	a.Thread, a.Link, a.Status = started.ID, started.Link, "running"
	if started.Dir != dir {
		a.Dir = started.Dir
	}
	return a, save()
}

func line(err error) string {
	text := []rune(strings.Join(strings.Fields(err.Error()), " "))
	return string(text[:min(len(text), 300)])
}

func (m *worker) progress(ctx context.Context, a attempt) (attempt, error) {
	if a.Thread == "" {
		r, err := m.load(a.Key)
		if err != nil {
			return a, err
		}
		saved := r.find(a.ID)
		if saved.ID == "" {
			a.Status = "unconfirmed"
			return a, nil
		}
		a = saved
		if a.Thread == "" && a.Root != "" && a.Dir != "" && !ended(a.Status) {
			found, _, err := t3.Inside(ctx, m.Node, a.Dir)
			if err != nil {
				return a, err
			}
			if len(found) == 1 {
				a.Thread, a.Link, a.Problem = found[0].ID, found[0].Link, ""
			}
		}
		if a.Thread == "" {
			return a, nil
		}
	}
	status, dir, err := t3.LatestRun(ctx, m.Node, a.Thread)
	if err != nil {
		return a, err
	}
	if dir != "" {
		a.Dir = dir
	}
	switch status {
	case "preparing", "queued", "starting", "running":
		a.Status = "running"
	case "waiting":
		a.Status = "waiting"
	case "completed", "failed":
		a.Status = status
	case "cancelled", "canceled", "interrupted", "rolled_back", "stopped":
		a.Status = "stopped"
	default:
		a.Status = "unknown"
	}
	if ended(a.Status) {
		if a.Ended.IsZero() {
			a.Ended = time.Now().UTC()
		}
	} else {
		a.Ended = time.Time{}
	}
	a.Commit = resultCommit(ctx, m.Node, a)
	return a, nil
}

func ended(status string) bool {
	return status == "completed" || status == "failed" || status == "stopped"
}

func (m *worker) remove(ctx context.Context, a attempt) error {
	rec, err := m.load(a.Key)
	if err != nil {
		return err
	}
	if len(rec.Attempts) == 0 {
		return os.RemoveAll(workDir(m.Node, a.Key, "")) // at most a prompt: the receipt comes before the rest
	}
	last := rec.find("")
	if last.ID != a.ID {
		return store.ErrWorkChanged
	}
	var inside []t3.Running
	if last.Root != "" {
		var busy bool
		if inside, busy, err = t3.Inside(ctx, m.Node, workDir(m.Node, a.Key, "")); err != nil {
			return err
		}
		if busy {
			return fmt.Errorf("%s still has a running or waiting thread", a.Key)
		}
		// The receipt was last written when the last start was over.
		if st, err := os.Stat(workDir(m.Node, a.Key, "receipt.json")); err != nil || time.Since(st.ModTime()) < 5*time.Minute {
			for _, v := range rec.Attempts {
				if v.Status == "unconfirmed" && v.Dir != "" && !slices.ContainsFunc(inside, func(r t3.Running) bool { return r.Dir == v.Dir }) {
					return fmt.Errorf("T3 may still be starting %s. Try again in five minutes", a.Key)
				}
			}
		}
	}
	if last.Root == last.Key {
		// A hub restored from a backup may not know of newer dependants.
		// They can only be on this machine, alongside the repository.
		entries, err := os.ReadDir(m.Data("work"))
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			b, err := os.ReadFile(filepath.Join(m.Data("work"), entry.Name(), "receipt.json"))
			if os.IsNotExist(err) {
				continue
			}
			var r receipt
			if err != nil || json.Unmarshal(b, &r) != nil {
				return errors.New("could not check which work still needs this repository")
			}
			other := r.find("")
			if other.Key != a.Key && (other.Root == a.Key || other.SourceRoot == a.Key) {
				return fmt.Errorf("%s still uses this repository. Remove it first", other.Key)
			}
		}
		// Older work has a project of its own in T3.
		dir := workDir(m.Node, a.Key, "source")
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			busy, err := t3.ProjectBusy(ctx, m.Node, dir)
			if err != nil {
				return err
			}
			if busy {
				return fmt.Errorf("the isolated project of %s still has a running or waiting thread", a.Key)
			}
			projects, err := t3.Projects(ctx, m.Node)
			if err != nil {
				return err
			}
			for _, p := range projects {
				if p.Dir == dir {
					if err := t3.RemoveProject(ctx, m.Node, dir); err != nil {
						return err
					}
					break
				}
			}
		}
	}
	for _, thread := range inside {
		if err := t3.Delete(ctx, m.Node, thread.ID); err != nil {
			return err
		}
	}
	return os.RemoveAll(workDir(m.Node, a.Key, ""))
}
