package hook

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/cron"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/settings"
)

const parallel = 4

func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Detached children can survive their daemon. Slot locks keep the same
// limit across a restart, independently of the per-hook lock.
func (q *queue) slot() (*os.File, error) {
	for i := range parallel {
		f, err := lockFile(filepath.Join(q.dir, fmt.Sprintf("slot-%d", i)))
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return f, err
		}
	}
	return nil, syscall.EWOULDBLOCK
}

func (q *queue) schedule(ctx context.Context, d *node.Daemon, wake <-chan struct{}) {
	active := map[string]bool{}
	type done struct {
		id  string
		err error
	}
	finished := make(chan done, parallel)
	retry := map[string]time.Time{}
	minute := time.NewTicker(time.Minute)
	defer minute.Stop()
	for ctx.Err() == nil {
		told := Told{}
		survivor, blocked := false, false
		hooks := slices.DeleteFunc(d.Settings().Hooks(), func(h settings.Hook) bool { return h.On != d.Name })
		errs := map[string]error{}
		for _, h := range hooks {
			told[h.Name], errs[h.Name] = q.state(h.ID)
		}
		// The one that ran longest ago is next.
		slices.SortStableFunc(hooks, func(a, b settings.Hook) int { return told[a.Name].last().Compare(told[b.Name].last()) })
		for _, h := range hooks {
			s, err := told[h.Name], errs[h.Name]
			switch {
			case err != nil:
				s.Problem = err.Error()
			case s.Running == nil && s.Waiting == 0:
			case h.Paused && !q.drains(h.ID):
			case active[h.ID]:
			case len(active) >= parallel:
				blocked = true
			case time.Now().Before(retry[h.ID]):
				blocked = true // runners of a former daemon can hold the places
				s.Problem = "could not start a runner. Trying again within a minute"
			default:
				// A runner belonging to the previous daemon can still be working.
				lock, err := lockFile(q.lockPath(h.ID))
				if errors.Is(err, syscall.EWOULDBLOCK) {
					survivor = true
					break
				}
				if err != nil {
					s.Problem = err.Error()
					break
				}
				node.Unlock(lock)
				args := []string{"admin", "hook-run", h.Name}
				if h.Paused {
					args = append(args, "--drain")
				}
				cmd := exec.Command(node.Program(), args...)
				cmd.Dir, cmd.Env = d.Home, d.Env()
				cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
				if err := cmd.Start(); err != nil {
					s.Problem = "could not start a runner"
					retry[h.ID] = time.Now().Add(time.Minute)
				} else {
					active[h.ID] = true
					go func() { finished <- done{h.ID, cmd.Wait()} }()
				}
			}
			told[h.Name] = s
		}
		_ = d.Tell("hooks", told)
		_ = q.crowd(blocked) // every time: a former daemon can have left the mark
		var refresh <-chan time.Time
		if len(active) > 0 || survivor {
			refresh = time.After(time.Second)
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-minute.C:
			_, _ = q.Exec("DELETE FROM seen WHERE expires<=?", time.Now().Unix())
		case <-refresh:
		case result := <-finished:
			delete(active, result.id)
			if result.err != nil {
				retry[result.id] = time.Now().Add(time.Minute)
			} else {
				delete(retry, result.id)
			}
		}
	}
}

func run(c *cli.Ctx) error {
	name := c.Text("name")
	h, err := c.Node.Settings().Hook(name)
	if err != nil {
		return err
	}
	q, err := openQueue(c.Node)
	if err != nil {
		return err
	}
	defer q.Close()
	lock, err := lockFile(q.lockPath(h.ID))
	if err != nil {
		return err
	}
	defer node.Unlock(lock)
	slot, err := q.slot()
	if err != nil {
		return err
	}
	defer node.Unlock(slot)
	for first := true; ; first = false {
		// Whoever ends this process ends neither the command nor what waits: the daemon starts another one within a minute.
		if c.Err() != nil {
			return nil
		}
		// Recheck the durable settings before each claim. A stopped hook keeps
		// what waits until it starts again. Only a move finishes it.
		n, err := node.OpenAt(c.Node.Home)
		if err != nil {
			return err
		}
		current, err := n.Settings().Hook(name)
		if err != nil || current.ID != h.ID || current.On != n.Name || current.Paused && !c.Has("--drain") {
			return nil
		}
		if _, err := os.Stat(q.crowdPath()); err == nil && !first {
			return nil // another hook waits for a place
		}
		r, d, err := q.claim(h.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if d.Hook == "" {
			r.Exit, r.Why = 1, "interrupted twice"
		} else {
			result := execute(context.WithoutCancel(c), n, current, d, q.log(r.ID))
			r.Exit, r.Why = result.Exit, result.Why
		}
		r.End = time.Now()
		tell, err := q.finish(current, r)
		if err != nil {
			return errors.Join(errStopped, err, lock.Truncate(1), lock.Sync())
		}
		if r.Exit == 0 {
			if err := notify.Solved(c, n, "hook/"+current.Name); err != nil {
				c.Note("%s", err)
			}
		} else if tell {
			if err := notify.Send(context.WithoutCancel(c), n, failure(current.Name, r)); err != nil {
				c.Note("%s", err)
			}
		}
	}
}

// last is when the hook had its turn. Zero: never.
func (s State) last() time.Time {
	if len(s.Last) == 0 {
		return time.Time{}
	}
	return s.Last[0].Start
}

func (q *queue) crowdPath() string { return filepath.Join(q.dir, "crowded") }

// crowd marks that a hook waits for a place. Runners look for it after each run and make room.
func (q *queue) crowd(on bool) error {
	if on {
		return os.WriteFile(q.crowdPath(), nil, 0600)
	}
	if err := os.Remove(q.crowdPath()); !os.IsNotExist(err) {
		return err
	}
	return nil
}

func failure(name string, r Run) notify.Message {
	return notify.Message{Title: "Hook " + name + " failed", Text: fmt.Sprintf("Run %s exited with code %d.", r.ID, r.Exit)}
}

func execute(ctx context.Context, n *node.Node, h settings.Hook, d Delivery, log string) cron.Result {
	cmd, err := cron.Prepare(n, h.Project, h.Dir, h.Command, h.Timeout)
	if err != nil {
		return cron.Result{Exit: 1, Why: err.Error()}
	}
	cmd.Log, cmd.In = log, bytes.NewReader(d.Body)
	cmd.Env = []string{"LYNK_HOOK_ID=" + d.ID}
	for k, v := range d.Header {
		if k == "" || strings.Trim(k, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != "" || strings.ContainsRune(v, 0) {
			continue
		}
		cmd.Env = append(cmd.Env, "HOOK_"+strings.ReplaceAll(strings.ToUpper(k), "-", "_")+"="+v)
	}
	return cron.Exec(ctx, cmd)
}
