package node

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/settings"
)

// ErrPaused is the answer to every change while the hub moves to another machine.
var ErrPaused = errors.New("the hub is moving to another machine. Try again in a few minutes")

// gate counts changes to what only the hub has: settings, vault and artifacts.
type gate struct {
	mu     sync.Mutex
	busy   int
	closed bool
	idle   chan struct{} // closed when the last change has ended
}

// BeginWrite is called before every change of what only the hub has. Call end when it is done.
func (d *Daemon) BeginWrite() (end func(), err error) {
	g := &d.writes
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil, ErrPaused
	}
	if g.busy++; g.busy == 1 {
		g.idle = make(chan struct{})
	}
	return sync.OnceFunc(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.busy--; g.busy == 0 {
			close(g.idle)
		}
	}), nil
}

// PauseWrites refuses new changes and waits for those that run. It stays like that, also after a restart, until ResumeWrites.
// When ctx ends first, changes go on as before.
func (d *Daemon) PauseWrites(ctx context.Context, ids ...string) error {
	id := "manual"
	if len(ids) > 0 {
		id = ids[0]
	}
	g := &d.writes
	g.mu.Lock()
	if g.closed {
		b, err := os.ReadFile(d.pauseMark())
		if err != nil || strings.TrimSpace(string(b)) != id {
			g.mu.Unlock()
			return ErrPaused
		}
	} else if err := WriteFile(d.pauseMark(), []byte(id)); err != nil {
		g.mu.Unlock()
		return err
	}
	g.closed = true
	busy, idle := g.busy, g.idle
	g.mu.Unlock()
	if busy == 0 {
		return nil
	}
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return errors.Join(ctx.Err(), d.ResumeWrites(id))
	}
}

func (d *Daemon) ResumeWrites(ids ...string) error {
	id := "manual"
	if len(ids) > 0 {
		id = ids[0]
	}
	g := &d.writes
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.closed {
		return nil
	}
	b, e := os.ReadFile(d.pauseMark())
	if e != nil || strings.TrimSpace(string(b)) != id {
		return ErrPaused
	}
	if _, e := os.Stat(d.Data("switch.json")); !os.IsNotExist(e) {
		return ErrPaused
	}
	if _, e := os.Stat(d.Data("hub-conflict")); !os.IsNotExist(e) {
		return ErrPaused
	}
	if e = os.Remove(d.pauseMark()); e != nil {
		return e
	}
	g.closed = false
	return nil
}

func (d *Daemon) pauseMark() string { return d.Data("writes-paused") }

// A role change is replayed before any module opens the store. Once this
// record exists the old writer must never reopen, even after a crash.
type transition struct {
	Files   settings.Files
	Archive string
	Source  string
}

func (n *Node) StageHub(f settings.Files, source string) error {
	if f.Rev == "" || f.Network().Term <= n.Settings().Network().Term {
		return errors.New("stale hub change")
	}
	if err := f.Valid(nil); err != nil {
		return err
	}
	if _, err := f.Machine(n.Name); err != nil {
		return err
	}
	if _, err := f.Machine(f.Network().Hub); err != nil {
		return err
	}
	return WriteJSON(n.Data("switch.json"), transition{f, n.Data("old-hub-" + time.Now().UTC().Format("2006-01-02T150405.000000000Z")), source})
}

func (n *Node) finishSwitch() error {
	b, e := os.ReadFile(n.Data("switch.json"))
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	var t transition
	if e = json.Unmarshal(b, &t); e != nil {
		return e
	}
	if err := os.MkdirAll(t.Archive, 0700); err != nil {
		return err
	}
	for _, part := range []string{"settings", "artifacts", "vault"} {
		dst := n.Data(part)
		saved := filepath.Join(t.Archive, part)
		if t.Source != "" {
			src := filepath.Join(t.Source, part)
			if _, err := os.Stat(src); os.IsNotExist(err) {
				continue
			} else if err != nil {
				return err
			}
		}
		if _, err := os.Stat(saved); os.IsNotExist(err) {
			if err = os.Rename(dst, saved); err != nil && !os.IsNotExist(err) {
				return err
			}
		} else if err != nil {
			return err
		}
		if t.Source != "" {
			if err := os.Rename(filepath.Join(t.Source, part), dst); err != nil {
				return err
			}
		}
	}
	m, e := t.Files.Machine(t.Files.Network().Hub)
	if e != nil {
		return e
	}
	id := n.Identity
	id.Hub = withPort(m.Address)
	if e = WriteJSON(n.Config("node.json"), id); e != nil {
		return e
	}
	if e = WriteJSON(n.Data("settings.json"), t.Files); e != nil {
		return e
	}
	for _, p := range []string{"backup-watch", "backup-overdue", "hub-conflict", "writes-paused", "hub-move.json", "switch.json"} {
		if e = os.Remove(n.Data(p)); e != nil && !os.IsNotExist(e) {
			return e
		}
	}
	if t.Source == n.Data("incoming-hub") {
		_ = os.RemoveAll(t.Source)
	}
	n.Identity = id
	n.files = t.Files
	return nil
}

// Activate is for an offline recovery or the receiving daemon. The staging
// folder is kept until all renames have been replayed.
func (n *Node) Activate(f settings.Files, source string) error {
	if err := n.StageHub(f, source); err != nil {
		return err
	}
	return n.finishSwitch()
}

// Follow never changes roles in place. A hub may have long-lived handles
// open on the store. Restart first, then archive it before opening anything.
func (d *Daemon) Follow(ctx context.Context, f settings.Files, announcement bool) error {
	d.role.Lock()
	defer d.role.Unlock()
	if d.switching {
		return ErrPaused
	}
	a, b := d.Settings().Network(), f.Network()
	if b.Term < a.Term {
		return errors.New("older hub term")
	}
	if b.Term == a.Term {
		if b.Hub != a.Hub {
			if _, err := os.Stat(d.Data("hub-conflict")); err == nil {
				return ErrPaused
			}
			if err := WriteFile(d.Data("hub-conflict"), []byte(b.Hub)); err != nil {
				return err
			}
			if d.IsHub() {
				_ = d.PauseWrites(context.WithoutCancel(ctx), "conflict")
			}
			return ErrPaused
		}
		if announcement || d.IsHub() {
			return nil
		}
		return d.adopt(f)
	}
	if err := f.Valid(nil); err != nil {
		return err
	}
	m, err := f.Machine(b.Hub)
	if err != nil {
		return err
	}
	if b.Hub == d.Name {
		return errors.New("missing hub transfer")
	}
	if d.IsHub() {
		// Persist retirement while holding the gate. Neither the caller
		// disconnecting nor an earlier move rolling back may reopen it.
		g := &d.writes
		g.mu.Lock()
		g.closed = true
		err := d.StageHub(f, "")
		busy, idle := g.busy, g.idle
		g.mu.Unlock()
		if err != nil {
			return err
		}
		d.switching = true
		if busy > 0 {
			<-idle
		}
		if d.Restart != nil {
			d.Restart()
		}
		return nil
	}
	id := d.Identity
	id.Hub = withPort(m.Address)
	if err := WriteJSON(d.Config("node.json"), id); err != nil {
		return err
	}
	if err := d.adopt(f); err != nil {
		return err
	}
	_ = os.Remove(d.Data("hub-conflict"))
	return nil
}

func (d *Daemon) receiveTerm(w http.ResponseWriter, r *http.Request) {
	var f settings.Files
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&f) != nil || f.Rev == "" {
		http.Error(w, "invalid settings", 400)
		return
	}
	if err := d.Follow(r.Context(), f, true); err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	Reply(w, true)
}

func (d *Daemon) discover(ctx context.Context) error {
	f := d.Settings()
	net := f.Network()
	var wg sync.WaitGroup
	for _, name := range f.Names("machines") {
		if name == d.Name {
			continue
		}
		wg.Go(func() {
			c, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			var l Look
			if d.JSON(c, name, "GET", "/look", nil, &l) != nil || l.Hub == "" {
				return
			}
			if l.Term > net.Term || l.Term == net.Term && l.Hub != net.Hub {
				var next settings.Files
				if d.JSON(c, name, "GET", "/settings", nil, &next) == nil {
					_ = d.Follow(c, next, true)
				}
			}
			if net.Hub == d.Name && (l.Term < net.Term || l.Term == net.Term && l.Hub != net.Hub) {
				_ = d.JSON(c, name, "POST", "/term", f, nil)
			}
		})
	}
	wg.Wait()
	return nil
}

func (d *Daemon) Promote(f settings.Files, dir string) error {
	d.role.Lock()
	defer d.role.Unlock()
	if d.switching || d.IsHub() || f.Network().Hub != d.Name || f.Network().Term <= d.Settings().Network().Term {
		return ErrPaused
	}
	if err := d.StageHub(f, dir); err != nil {
		return err
	}
	d.switching = true
	if d.Restart != nil {
		d.Restart()
	}
	return nil
}

// Reclaim skips the term promised to a lost target. The settings commit is
// the decision. A restart can finish releasing the pause from that commit.
func (d *Daemon) Reclaim(ctx context.Context, id string, term uint64) error {
	d.role.Lock()
	defer d.role.Unlock()
	if d.switching || !d.IsHub() || d.Settings().Network().Term != term || term+2 < term {
		return ErrPaused
	}
	if err := d.PauseWrites(ctx, id); err != nil {
		return err
	}
	d.saving.Lock()
	defer d.saving.Unlock()
	r, err := d.Repo()
	if err != nil {
		return err
	}
	f := d.Settings()
	network := f.Network()
	network.Term += 2
	next, err := r.Save(ctx, settings.Change{Base: f.Rev, By: d.Name, Why: "Recover after a lost move target", Files: map[string]string{"network.yaml": settings.Encode(network)}})
	if err != nil {
		return err
	}
	return d.adopt(next)
}

func (n *Node) MoveProblem() string {
	path := n.Data("hub-move.json")
	info, err := os.Stat(path)
	if err != nil || time.Since(info.ModTime()) < 5*time.Minute {
		return ""
	}
	var m struct{ Step, Target string }
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &m) != nil || m.Step != "commit" {
		return ""
	}
	return "Waiting for " + m.Target + ". If it is lost, run lynk admin recover --force on " + n.Name + ". Changes made on " + m.Target + " may be lost."
}
