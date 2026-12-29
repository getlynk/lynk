package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/getlynk/lynk/internal/hook"
)

func (h *hub) check(ctx context.Context) error {
	now := time.Now().UTC()
	due, err := h.db.DueWork(ctx, now)
	if err != nil {
		return err
	}
	var first error
	for _, a := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		end, err := h.BeginWrite()
		if err != nil {
			return err
		}
		err = h.advance(ctx, a, now)
		end()
		if err != nil && first == nil {
			first = err
		}
	}
	return errors.Join(first, h.tell(ctx))
}

func (h *hub) advance(ctx context.Context, a attempt, now time.Time) error {
	if a.Status == "starting" {
		// Only reconcile a start abandoned by a previous daemon. Let an in-flight
		// start record its own reply before checking the thread or notifying a hook.
		h.repos.Lock()
		current, err := h.db.Work(ctx, a.Key)
		h.repos.Unlock()
		if err != nil || current.ID == a.ID && current != a {
			return err
		}
	}
	if a.Ended.IsZero() && h.has(a.Machine) {
		next, err := h.local(ctx, "progress", task{Attempt: a})
		if err != nil {
			return err
		}
		if next == a {
			return nil
		}
		if err = h.db.UpdateWork(ctx, next); err != nil {
			return err
		}
		a = next
	}
	if a.Ended.IsZero() {
		return nil
	}
	if now.Sub(a.Ended) >= 90*24*time.Hour {
		history, err := h.db.WorkHistory(ctx, a.Key)
		if err != nil || len(history) == 0 || history[0].ID != a.ID {
			return err
		}
		for _, prior := range history {
			if prior.Ended.IsZero() {
				return nil
			}
		}
		_, err = h.remove(ctx, a.Key, a.ID)
		return err
	}
	if a.Then != "" && !a.Sent {
		dest, err := h.Settings().Hook(a.Then)
		if err != nil || dest.ID != a.HookID {
			return errors.New("the hook for " + a.Key + " is gone")
		}
		body, _ := json.Marshal(map[string]string{"key": a.Key, "project": a.Project, "status": a.Status, "commit": a.Commit, "machine": a.Machine, "thread": a.Thread, "link": a.Link})
		msg := hook.Delivery{Hook: a.HookID, ID: fmt.Sprintf("work/%s/%d/%s", a.Key, a.Attempt, a.ID), Via: "work", At: a.Ended, Body: body}
		send, cancel := context.WithTimeout(ctx, 15*time.Second)
		err = hook.Deliver(send, h.Node, dest, msg)
		cancel()
		if err != nil {
			return err
		}
		a.Sent = true
		if err = h.db.UpdateWork(ctx, a); err != nil {
			return err
		}
	}
	return nil
}
