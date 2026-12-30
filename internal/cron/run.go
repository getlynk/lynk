package cron

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/settings"
)

const keep = 30

type job struct {
	n *node.Node
	settings.Cron
}

func (j job) path(file string) string { return j.n.State("crons", j.Name, file) }

func (j job) check() error { return Check(j.n, j.Project, j.Dir, j.Command) }

func read(path string, v any) error {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

var busy = errors.New("this cron is running. Wait for it to finish")

func (j job) lock() (*os.File, error) {
	if err := os.MkdirAll(j.path(""), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(j.path("lock"), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, busy
		}
		return nil, err
	}
	return f, nil
}

type history struct {
	Running *Run
	Last    []Run
}

var writeState = node.WriteJSON

func (j job) finish(h *history, r Run) error {
	r.End = time.Now()
	r.Duration = max(0, r.End.Sub(r.Start))
	h.Running = nil
	h.Last = append([]Run{r}, h.Last...)
	old := h.Last[min(keep, len(h.Last)):]
	h.Last = h.Last[:len(h.Last)-len(old)]
	if err := writeState(j.path("history.json"), h); err != nil {
		return err
	}
	for _, gone := range old {
		_ = os.Remove(j.path(gone.ID + ".log"))
	}
	return nil
}

func (j job) report(ctx context.Context, r Run) error {
	key := "cron/" + j.Name
	if r.Exit == 0 {
		return notify.Solved(ctx, j.n, key)
	}
	return notify.Report(ctx, j.n, j.trouble(r))
}
func (j job) trouble(r Run) notify.Trouble {
	dir, _ := Folder(j.n, j.Project, j.Dir)
	return notify.Trouble{Key: "cron/" + j.Name, Run: r.ID, Title: j.Name + " failed on " + j.n.Name, Project: dir, Do: j.OnFail, Readme: j.Readme, Log: fmt.Sprintf("Exit %d. %s\n%s", r.Exit, r.Why, r.Tail)}
}

// A surviving runner owns the file lock across daemon restarts. Only an
// abandoned history entry can be read under a newly acquired lock.
func (j job) recover(h *history) error {
	if h.Running == nil {
		return nil
	}
	f, err := j.lock()
	if errors.Is(err, busy) {
		return nil
	}
	if err != nil {
		return err
	}
	defer node.Unlock(f)
	return j.recoverLocked(h)
}

func (j job) recoverLocked(h *history) error {
	*h = history{}
	if err := read(j.path("history.json"), h); err != nil {
		*h = history{}
		return err
	}
	if h.Running == nil {
		return nil
	}
	r := *h.Running
	r.Exit, r.Why = 1, "machine went off"
	return j.finish(h, r)
}

func (j job) launch(by, id string) (*exec.Cmd, error) {
	cmd := exec.Command(node.Program(), "admin", "cron-run", j.Name)
	cmd.Dir = j.n.Home
	cmd.Env = append(j.n.Env(), "LYNK_BY="+by, "LYNK_RUN_ID="+id)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd, cmd.Start()
}

func run(c *cli.Ctx) error {
	name := c.Text("name")
	if err := settings.GoodName(name); err != nil {
		return err
	}
	j := job{c.Node, settings.Cron{Name: name}}
	if c.By == "missed" && !j.n.IsHub() && !j.catchUp(c) {
		return nil
	}
	f, err := j.lock()
	if err != nil {
		return err
	}
	r, err := j.runLocked(c)
	node.Unlock(f)
	if r.ID == "" {
		return err
	}
	if err != nil {
		r.Exit = 1
		r.Why = "could not save run history: " + err.Error()
	}
	if reportErr := j.report(context.Background(), r); reportErr != nil {
		c.Note("%s", reportErr)
	}
	if err != nil {
		return err
	}
	if r.Exit == 3 {
		return cli.Exit(3)
	}
	if r.Exit != 0 {
		return cli.Exit(1)
	}
	return nil
}

// Check the hub in the detached runner so a slow peer cannot delay other crons.
func (j job) catchUp(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	f, err := j.n.Newest(ctx)
	if err != nil {
		return true
	}
	local, err := j.n.Settings().Cron(j.Name)
	latest, e := f.Cron(j.Name)
	if err != nil || e != nil || latest.Paused || latest.On != j.n.Name || latest.Missed != "run" || local.When != latest.When || zone(local, j.n.Settings()) != zone(latest, f) {
		return false
	}
	// Another command or readme does not undo the missed run. Give the new one a moment to arrive.
	for ctx.Err() == nil {
		if n, e := node.OpenAt(j.n.Home); e == nil {
			if now, e := n.Settings().Cron(j.Name); e == nil && now == latest {
				break
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
	return true
}

func (j *job) runLocked(c *cli.Ctx) (Run, error) {
	name := j.Name
	// Reopen under the lock. A move may have drained us since launch.
	fresh, err := node.OpenAt(c.Node.Home)
	if err != nil {
		return Run{}, err
	}
	j.Cron, err = fresh.Settings().Cron(name)
	if err != nil {
		return Run{}, err
	}
	if j.On != j.n.Name || j.Paused && (c.By == "schedule" || c.By == "missed") {
		return Run{}, errors.New("this cron is stopped or has moved")
	}
	id := os.Getenv("LYNK_RUN_ID")
	if id == "" {
		id = newID()
	}
	if _, err := time.Parse(idFormat, id); err != nil {
		return Run{}, errors.New("invalid run id")
	}
	var h history
	recoveryErr := j.recoverLocked(&h)
	if recoveryErr != nil && (h.Running != nil || len(h.Last) == 0) {
		return Run{}, recoveryErr
	}
	r := Run{ID: id, Start: time.Now(), By: c.By}
	h.Running = &r
	startErr := writeState(j.path("history.json"), h)
	j.execute(&r)
	return r, errors.Join(recoveryErr, startErr, j.finish(&h, r))
}

const idFormat = "20060102T150405.000000000Z"

func newID() string { return time.Now().UTC().Format(idFormat) }

func (j job) execute(r *Run) {
	cmd, err := Prepare(j.n, j.Project, j.Dir, j.Command, j.Timeout)
	if err != nil {
		r.Exit, r.Why = 1, err.Error()
		return
	}
	cmd.Log = j.path(r.ID + ".log")
	result := Exec(context.Background(), cmd)
	r.Exit, r.Why, r.Tail = result.Exit, result.Why, result.Tail
}

func (j job) stream(ctx context.Context, w io.Writer, id string, done <-chan error) error {
	var file *os.File
	var result error
	for {
		if file == nil {
			f, err := os.Open(j.path(id + ".log"))
			if err == nil {
				file = f
				defer file.Close()
			} else if !os.IsNotExist(err) {
				return err
			}
		}
		if file != nil {
			if _, err := io.Copy(w, file); err != nil {
				return err
			}
		}
		if done == nil {
			return result
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case result = <-done:
			done = nil
		case <-time.After(100 * time.Millisecond):
		}
	}
}
