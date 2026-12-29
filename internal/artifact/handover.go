package artifact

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

	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
)

// Only the old daemon owns the decision. Before commit the target can never
// start writing. After commit only explicit recovery can supersede the target.
type transfer struct {
	ID, Target, Step, Rev string
	Term                  uint64
}

func Handover(ctx context.Context, n *node.Node, to string) error {
	if _, err := n.Find(to); err != nil {
		return err
	}
	return n.JSON(ctx, n.Settings().Network().Hub, "POST", "/move-hub", to, nil)
}

func readMove(path string) (m transfer, err error) {
	b, e := os.ReadFile(path)
	if e != nil {
		return m, e
	}
	err = json.Unmarshal(b, &m)
	return m, err
}

func moves(d *node.Daemon, s *store.Store) {
	var mu sync.Mutex
	path := d.Data("hub-move.json")
	if !d.IsHub() {
		d.Every("discard cancelled transfer", node.Retry, func(ctx context.Context) error {
			mu.Lock()
			defer mu.Unlock()
			dir := d.Data("incoming-hub")
			m, e := readMove(filepath.Join(dir, "transfer.json"))
			if os.IsNotExist(e) {
				return nil
			}
			if e != nil {
				return e
			}
			if _, err := os.Stat(d.Data("switch.json")); !os.IsNotExist(err) {
				return nil
			}
			net := d.Settings().Network()
			if net.Term < m.Term {
				return nil
			}
			if net.Term == m.Term {
				var active string
				c, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				if err := d.JSON(c, net.Hub, "GET", "/move-id", nil, &active); err != nil {
					return err
				}
				if active == m.ID {
					return nil
				}
			}
			// Keep the ID readable until the whole staging directory is
			// out of the way. Startup finishes interrupted deletions.
			gone := d.Data(".deleting-incoming-hub")
			if err := os.Rename(dir, gone); err != nil {
				return err
			}
			return os.RemoveAll(gone)
		})
		d.Mux.HandleFunc("POST /recover-hub", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			var name string
			if r.Header.Get("X-Lynk-From") != d.Name || json.NewDecoder(r.Body).Decode(&name) != nil || filepath.Base(name) != name || !strings.HasPrefix(name, "recover-") {
				http.Error(w, "invalid recovery", 400)
				return
			}
			repo := settings.Repo{Dir: d.Data(name, "settings")}
			f, e := repo.Load(r.Context())
			if e != nil || d.Promote(f, d.Data(name)) != nil {
				http.Error(w, "cannot install recovered hub", 409)
				return
			}
			node.Reply(w, true)
		})
		d.Mux.HandleFunc("POST /handover", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			var m transfer
			if json.NewDecoder(r.Body).Decode(&m) != nil || m.Target != d.Name || store.IDOrNone(m.ID) == "" || m.Term != d.Settings().Network().Term || r.Header.Get("X-Lynk-From") != d.Settings().Network().Hub {
				http.Error(w, "invalid transfer", 409)
				return
			}
			if err := receiveMove(r.Context(), d, m); err != nil {
				node.Reject(w, err, 500)
				return
			}
			node.Reply(w, true)
		})
		return
	}
	d.Mux.HandleFunc("GET /move-id", func(w http.ResponseWriter, r *http.Request) {
		m, err := readMove(path)
		if err != nil && !os.IsNotExist(err) {
			http.Error(w, "cannot check move", 503)
			return
		}
		node.Reply(w, m.ID)
	})
	d.Mux.HandleFunc("POST /reclaim-hub", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var id string
		m, err := readMove(path)
		if err != nil || m.Step != "commit" || json.NewDecoder(r.Body).Decode(&id) != nil || id != m.ID || m.Term != d.Settings().Network().Term {
			http.Error(w, "move changed", 409)
			return
		}
		ctx := context.WithoutCancel(r.Context())
		if err = s.MarkRecovered(ctx, d.Name); err == nil {
			err = d.Reclaim(ctx, id, m.Term)
		}
		if err == nil {
			err = finishMove(ctx, d, m)
		}
		if err != nil {
			node.Reject(w, err, 503)
			return
		}
		node.Reply(w, true)
	})
	d.Every("finish hub move", node.Retry, func(ctx context.Context) error {
		_ = d.Tell("move_problem", d.MoveProblem())
		// Without a move to finish, never hold the lock a new move asks for.
		if _, e := os.Stat(path); os.IsNotExist(e) || !mu.TryLock() {
			return nil
		}
		defer mu.Unlock()
		m, e := readMove(path)
		if os.IsNotExist(e) {
			return nil
		}
		if e != nil {
			return e
		}
		return finishMove(ctx, d, m)
	})
	d.Mux.HandleFunc("POST /move-hub", func(w http.ResponseWriter, r *http.Request) {
		if !mu.TryLock() {
			http.Error(w, "a move is in progress", 409)
			return
		}
		defer mu.Unlock()
		var to string
		if json.NewDecoder(r.Body).Decode(&to) != nil || to == d.Name {
			http.Error(w, "choose another machine", 400)
			return
		}
		if _, err := d.Find(to); err != nil {
			http.Error(w, "unknown machine", 400)
			return
		}
		if _, e := os.Stat(path); !os.IsNotExist(e) {
			http.Error(w, "a move is in progress", 409)
			return
		}
		if err := beginMove(r.Context(), d, to); err != nil {
			node.Reject(w, err, 503)
			return
		}
		node.Reply(w, true)
	})
}
func beginMove(ctx context.Context, d *node.Daemon, to string) error {
	path := d.Data("hub-move.json")
	m := transfer{ID: store.NewID(), Target: to, Step: "copy", Term: d.Settings().Network().Term}
	if err := node.WriteJSON(path, m); err != nil {
		return err
	}
	if err := d.PauseWrites(ctx, m.ID); err != nil {
		_ = os.Remove(path)
		return err
	}
	m.Rev = d.Settings().Rev
	// Nothing writes now. While the target takes its copy, this hub makes one too: the new hub can be lost before its
	// first backup. Without it, such as on a full disk, the move goes on.
	var kept string
	var keeping sync.WaitGroup
	keeping.Go(func() {
		var err error
		if kept, err = keepOwn(ctx, d.Node); err != nil {
			d.Log.Error("copy before a move", "error", err)
		}
	})
	err := d.JSON(ctx, to, "POST", "/handover", m, nil)
	keeping.Wait()
	if err != nil {
		if kept != "" {
			err = errors.Join(err, os.RemoveAll(kept))
		}
		return errors.Join(err, finishMove(ctx, d, m))
	}
	m.Step = "commit"
	if err := node.WriteJSON(path, m); err != nil {
		return err
	}
	if err := finishMove(ctx, d, m); err != nil {
		return node.Fix("hub_move", to+" does not answer since the move was decided. The move continues when it returns. Only if it is lost, run lynk admin recover --force on "+d.Name, "lynk machine doctor "+to, false)
	}
	return nil
}

func finishMove(ctx context.Context, d *node.Daemon, m transfer) error {
	if m.Step == "copy" || m.Step == "commit" && d.Settings().Network().Term > m.Term+1 {
		if err := d.ResumeWrites(m.ID); err != nil {
			return err
		}
		if err := os.Remove(d.Data("hub-move.json")); err != nil {
			return err
		}
		return d.Tell("move_problem", "")
	}
	if m.Step != "commit" {
		return errors.New("unknown transfer step")
	}
	if err := d.PauseWrites(ctx, m.ID); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var l node.Look
	if err := d.JSON(ctx, m.Target, "GET", "/look", nil, &l); err != nil {
		return err
	}
	if l.Term > m.Term {
		var f settings.Files
		if err := d.JSON(ctx, m.Target, "GET", "/settings", nil, &f); err != nil {
			return err
		}
		return d.Follow(ctx, f, true)
	}
	return d.JSON(ctx, m.Target, "POST", "/handover", m, nil)
}

func receiveMove(ctx context.Context, d *node.Daemon, m transfer) error {
	ready := d.Data("incoming-hub")
	if m.Step == "commit" {
		got, e := readMove(filepath.Join(ready, "transfer.json"))
		if e != nil || got.ID != m.ID || got.Rev != m.Rev {
			return errors.New("the checked copy is missing")
		}
		repo := settings.Repo{Dir: filepath.Join(ready, "settings")}
		f, e := repo.Load(ctx)
		if e != nil {
			return e
		}
		return d.Promote(f, ready)
	}
	if m.Step != "copy" {
		return errors.New("unknown transfer step")
	}
	if _, err := os.Stat(d.Data("switch.json")); !os.IsNotExist(err) {
		return node.ErrPaused
	}
	dir, err := os.MkdirTemp(d.Data(), "move-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	_, err = (client{ctx, d.Node}).pull(d.Settings().Network().Hub, "live", dir, "")
	if err != nil {
		return err
	}
	if err = project.MergeVault(ctx, d.Node, filepath.Join(dir, "vault")); err != nil {
		return err
	}
	repo := settings.Repo{Dir: filepath.Join(dir, "settings")}
	f, err := repo.Load(ctx)
	if err != nil || f.Rev != m.Rev || f.Network().Term != m.Term {
		return errors.New("settings changed during the move")
	}
	network := f.Network()
	if network.Backup == d.Name || network.Backup == "" {
		// Decided with the move, so that the new hub is never without a place for its copies.
		network.Backup = ""
		old, _ := f.Machine(network.Hub)
		if mode := old.Groups["backup"]; mode == "allow" || mode == "prefer" || old.AlwaysOn && mode != "deny" {
			network.Backup = old.Name
		}
	}
	network.Term++
	network.Hub = d.Name
	if _, err = repo.Save(ctx, settings.Change{Base: f.Rev, By: d.Name, Why: "Move hub to " + d.Name, Files: map[string]string{"network.yaml": settings.Encode(network)}}); err != nil {
		return err
	}
	if err = node.WriteJSON(filepath.Join(dir, "transfer.json"), m); err != nil {
		return err
	}
	if err = os.RemoveAll(ready); err != nil {
		return err
	}
	return os.Rename(dir, ready)
}
