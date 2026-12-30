package hook

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cron"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

// Deliver takes a delivery to the machine of its hook and comes back when it is safe there. ErrLater means: not now.
// It is for LYNK itself, on any machine. The gateway has a client of its own that only knows Token.
func Deliver(ctx context.Context, n *node.Node, h settings.Hook, d Delivery) error {
	if d.Hook == "" {
		d.Hook = h.ID
	}
	if d.ID == "" {
		d.ID = randomID()
	}
	if d.Via == "" {
		d.Via = "work"
	}
	if d.Hook != h.ID {
		return ErrLater
	}
	if err := n.JSON(ctx, h.On, "POST", "/hook/send", d, nil); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrLater
	}
	return nil
}

func (q *queue) accept(n *node.Node, d Delivery, internal bool) error {
	if d.ID == "" || len(d.ID) > HeaderLimit || strings.ContainsRune(d.ID, 0) || len(d.Body) > bodyLimit {
		return ErrLater
	}
	header := http.Header{}
	size := 0
	for k, v := range d.Header {
		size += len(k) + len(v)
		if size > HeaderLimit || strings.ContainsAny(v, "\x00\r\n") {
			return ErrLater
		}
		header.Add(k, v)
	}
	tx, err := q.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, h := range n.Settings().Hooks() {
		if h.ID != d.Hook || h.On != n.Name || h.Paused {
			continue
		}
		if internal {
			if d.Via != "run" && d.Via != "work" {
				return ErrLater
			}
		} else if d.Via != Private && (d.Via != h.Via || d.Via != Domain && d.Via != Funnel) {
			return ErrLater
		}
		d.Header = approvedHeader(header, h.Verify)
		if d.Via == "work" {
			if ok, _ := Match(h.Only, d.Header, d.Body); !ok {
				return nil
			}
		}
		return q.enqueue(tx, h, d)
	}
	return ErrLater
}

func Start(d *node.Daemon) {
	startReceiver(d)
	q, openErr := openQueue(d.Node)
	wake := make(chan struct{}, 1)
	signal := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	deliver := func(internal bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var msg Delivery
			if openErr != nil || json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&msg) != nil || q.accept(d.Node, msg, internal) != nil {
				http.Error(w, ErrLater.Error(), http.StatusServiceUnavailable)
				return
			}
			signal()
			w.WriteHeader(http.StatusAccepted)
		}
	}
	d.Own("POST", "/hook/deliver", Token(d.Key), deliver(false))
	d.Mux.HandleFunc("POST /hook/send", deliver(true))
	if openErr != nil {
		d.Every("hooks", time.Minute, func(context.Context) error {
			told := Told{}
			for _, h := range d.Settings().Hooks() {
				if h.On == d.Name {
					told[h.Name] = State{Hook: h.ID, Problem: "cannot open the hook queue. Check the disk and restart LYNK"}
				}
			}
			_ = d.Tell("hooks", told)
			return openErr
		})
		return
	}
	d.Mux.HandleFunc("POST /hook/check", func(w http.ResponseWriter, r *http.Request) {
		var h settings.Hook
		if json.NewDecoder(r.Body).Decode(&h) != nil || h.On != d.Name {
			http.Error(w, "check the target machine", 400)
			return
		}
		if err := cron.Check(d.Node, h.Project, h.Dir, h.Command); err != nil {
			node.Reject(w, err, 400)
			return
		}
		node.Reply(w, true)
	})
	d.Mux.HandleFunc("POST /hook/ready", func(w http.ResponseWriter, r *http.Request) {
		var want settings.Hook
		if json.NewDecoder(r.Body).Decode(&want) != nil {
			http.Error(w, "invalid hook", 400)
			return
		}
		h, err := d.Settings().Hook(want.Name)
		node.Reply(w, err == nil && reflect.DeepEqual(want, h))
	})
	d.Mux.HandleFunc("POST /hook/read", q.read)
	d.Mux.HandleFunc("POST /hook/resume/{name}", func(w http.ResponseWriter, r *http.Request) {
		h, err := d.Settings().Hook(r.PathValue("name"))
		if err != nil || h.On != d.Name || h.ID != r.URL.Query().Get("id") {
			http.Error(w, "the hook has moved", 409)
			return
		}
		if errors.Is(q.stopped(h.ID), errStopped) {
			lock, err := lockFile(q.lockPath(h.ID))
			if err != nil {
				http.Error(w, "the hook is busy", 409)
				return
			}
			defer node.Unlock(lock)
			if err = errors.Join(lock.Truncate(0), lock.Sync()); err != nil {
				http.Error(w, "cannot resume. Check the disk", 500)
				return
			}
		}
		signal()
		node.Reply(w, true)
	})
	d.Mux.HandleFunc("POST /hook/drain/{name}", func(w http.ResponseWriter, r *http.Request) {
		h, err := d.Settings().Hook(r.PathValue("name"))
		if err != nil || h.On != d.Name || h.ID != r.URL.Query().Get("id") {
			http.Error(w, "the hook has moved", 409)
			return
		}
		if !h.Paused {
			http.Error(w, "the hook is no longer paused", 409)
			return
		}
		waiting := r.URL.Query().Get("waiting")
		if err := q.stopped(h.ID); err != nil && waiting != "drop" {
			node.Reject(w, err, 409)
			return
		}
		switch waiting {
		case "run":
			q.drain(h.ID)
		case "drop":
			if err := q.drop(h.ID); err != nil {
				http.Error(w, "cannot change the queue", 500)
				return
			}
		default:
			if s, err := q.state(h.ID); err != nil || s.Waiting > 0 {
				node.Reject(w, node.Fix("hook_waiting", "deliveries still wait. Start the hook so they finish, or remove it", "lynk hook start "+h.Name, true), 409)
				return
			}
		}
		got, err := q.export(h.ID)
		if err != nil {
			http.Error(w, "cannot read the receipts", 500)
			return
		}
		if got == nil {
			signal()
		}
		node.Reply(w, got)
	})
	d.Mux.HandleFunc("POST /hook/receipts/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var got receipts
		if settings.GoodName(id) != nil || json.NewDecoder(r.Body).Decode(&got) != nil {
			http.Error(w, "invalid receipts", 400)
			return
		}
		if err := q.importSeen(id, got); err != nil {
			http.Error(w, "cannot save the receipts", 500)
			return
		}
		node.Reply(w, true)
	})
	d.OnChange(func(_, _ settings.Files) { signal() })
	d.Go(func(ctx context.Context) {
		defer q.Close()
		q.schedule(ctx, d, wake)
	})
}
