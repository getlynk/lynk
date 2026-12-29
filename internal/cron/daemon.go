package cron

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

type cursor struct {
	When, Zone string
	Next       time.Time
}

func zone(c settings.Cron, f settings.Files) string {
	if c.Zone != "" {
		return c.Zone
	}
	if z := f.Network().Zone; z != "" {
		return z
	}
	return "UTC"
}

// Keep the next absolute instant on disk. A backwards clock correction must
// not repeat elapsed slots. A long gap produces at most one catch-up.
func (p *cursor) advance(c settings.Cron, z string, now time.Time) (string, error) {
	by := ""
	if c.Paused {
		*p = cursor{}
		return "", nil
	}
	if p.When == c.When && p.Zone == z && !p.Next.IsZero() {
		if p.Next.After(now) {
			if p.Next.Sub(now) <= 24*time.Hour {
				return "", nil
			}
			next, err := Next(c.When, z, now, 1)
			if err != nil {
				return "", err
			}
			if p.Next.Sub(next[0]) > 24*time.Hour {
				p.Next = next[0]
			}
			return "", nil
		}
		if now.Sub(p.Next) < time.Minute {
			by = "schedule"
		} else if c.Missed == "run" {
			by = "missed"
		}
	}
	next, err := Next(c.When, z, now, 1)
	if err != nil {
		return "", err
	}
	*p = cursor{c.When, z, next[0]}
	return by, nil
}

func (j job) tick(ctx context.Context, f settings.Files, now time.Time, check bool, problem string, unsaved map[string]cursor) (State, error) {
	state := State{Rev: f.Rev, Problem: problem}
	var h history
	if err := read(j.path("history.json"), &h); err != nil {
		return state, err
	}
	if h.Running != nil {
		id := h.Running.ID
		if err := j.recover(&h); err != nil {
			if h.Running != nil || len(h.Last) == 0 {
				return state, err
			}
			state.Problem = err.Error()
		}
		if h.Running == nil && len(h.Last) > 0 && h.Last[0].ID == id && h.Last[0].Why == "machine went off" {
			go j.report(ctx, h.Last[0])
		}
	}
	state.Running, state.Last = h.Running, h.Last
	if check {
		state.Problem = ""
		if err := j.check(); err != nil {
			state.Problem = err.Error()
		}
	}
	path := j.path("next.json")
	// Keep consumed slots in memory until the disk accepts the new cursor.
	p, dirty := unsaved[j.Name]
	if !dirty {
		if err := read(path, &p); err != nil {
			return state, err
		}
	}
	old := p
	by, err := p.advance(j.Cron, zone(j.Cron, f), now)
	if err != nil {
		return state, err
	}
	state.Next = p.Next
	if dirty || !p.Next.Equal(old.Next) || p.When != old.When || p.Zone != old.Zone {
		if err = writeState(path, p); err != nil {
			unsaved[j.Name] = p
		} else {
			delete(unsaved, j.Name)
		}
	}
	if by != "" && h.Running == nil {
		cmd, err := j.launch(by, newID())
		if err != nil {
			return state, err
		}
		go cmd.Wait()
	}
	return state, err
}

func Start(d *node.Daemon) {
	d.Mux.HandleFunc("POST /cron/ready", func(w http.ResponseWriter, r *http.Request) {
		var want settings.Cron
		if json.NewDecoder(r.Body).Decode(&want) != nil || settings.GoodName(want.Name) != nil {
			http.Error(w, "invalid cron", 400)
			return
		}
		// The daemon adopts settings in memory just before writing the copy
		// that a new command will read. Acknowledge only the durable copy.
		n, err := node.OpenAt(d.Home)
		if err != nil {
			http.Error(w, "cannot read settings", 500)
			return
		}
		got, err := n.Settings().Cron(want.Name)
		node.Reply(w, err == nil && got == want)
	})
	d.Mux.HandleFunc("POST /cron/check", func(w http.ResponseWriter, r *http.Request) {
		var c settings.Cron
		if json.NewDecoder(r.Body).Decode(&c) != nil || c.On != d.Name {
			http.Error(w, "check the target machine", 400)
			return
		}
		if err := (job{d.Node, c}).check(); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		node.Reply(w, true)
	})
	d.Mux.HandleFunc("POST /cron/idle/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if settings.GoodName(name) != nil {
			http.Error(w, "invalid name", 400)
			return
		}
		j := job{d.Node, settings.Cron{Name: name}}
		lock, err := j.lock()
		if err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		defer lock.Close()
		if r.URL.Query().Has("paused") {
			fresh, err := node.OpenAt(d.Home)
			if err != nil {
				http.Error(w, "cannot read settings", 500)
				return
			}
			c, err := fresh.Settings().Cron(name)
			if err != nil || !c.Paused || c.On != d.Name {
				node.Reply(w, false)
				return
			}
			if err = os.Remove(j.path("next.json")); err != nil && !os.IsNotExist(err) {
				http.Error(w, "cannot reset schedule", 500)
				return
			}
		}
		node.Reply(w, true)
	})
	wake := make(chan struct{}, 1)
	d.OnChange(func(old, f settings.Files) {
		for _, c := range old.Crons() {
			if c.On != d.Name {
				continue
			}
			next, err := f.Cron(c.Name)
			if err != nil || next.On != d.Name || c.Paused != next.Paused {
				_ = os.Remove((job{d.Node, c}).path("next.json"))
			}
		}
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	d.Go(func(ctx context.Context) {
		unsaved := map[string]cursor{}
		var prev Told
		var rev string
		var recheck time.Time
		var crons []settings.Cron
		for ctx.Err() == nil {
			f := d.Settings()
			now := time.Now()
			check := rev != f.Rev || !now.Before(recheck)
			if check {
				crons = f.Crons()
				for name := range unsaved {
					c, e := f.Cron(name)
					if e != nil || c.On != d.Name || c.Paused {
						delete(unsaved, name)
					}
				}
				rev = f.Rev
				recheck = now.Add(time.Minute)
			}
			told := Told{}
			for _, c := range crons {
				if c.On != d.Name {
					continue
				}
				state, err := (job{d.Node, c}).tick(ctx, f, now, check, prev[c.Name].Problem, unsaved)
				if err != nil {
					state.Problem = err.Error()
				}
				told[c.Name] = state
			}
			_ = d.Tell("crons", told)
			prev = told
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-time.After(time.Second):
			}
		}
	})
}

// A pause is saved first, then the source proves that its durable copy is
// paused and that no runner holds the local lock. A late runner rechecks the
// same copy under that lock. Never transfer on a missing acknowledgement.
func drain(ctx context.Context, n *node.Node, f settings.Files, c settings.Cron, by string) (settings.Files, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	path := "/cron/idle/" + c.Name
	if err := n.JSON(ctx, c.On, "POST", path, nil, nil); err != nil {
		return f, fmt.Errorf("cannot release %s on %s: %w", c.Name, c.On, err)
	}
	if !c.Paused {
		c.Paused = true
		var err error
		f, err = n.SaveFrom(ctx, settings.Change{By: by, Base: f.Rev, Why: "Pause " + c.Name + " before transfer", Files: map[string]string{"crons/" + c.Name + ".yaml": settings.Encode(c)}})
		if err != nil {
			return f, err
		}
	}
	for {
		var ok bool
		if err := n.JSON(ctx, c.On, "POST", path+"?paused", nil, &ok); err != nil {
			return f, fmt.Errorf("left %s paused. Check %s before continuing: %w", c.Name, c.On, err)
		}
		if ok {
			return f, nil
		}
		select {
		case <-ctx.Done():
			return f, errors.New("the old machine has not confirmed the pause. Check it and try again")
		case <-time.After(100 * time.Millisecond):
		}
	}
}
