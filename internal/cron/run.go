package cron

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
)

const logLimit = 5 << 20
const keep = 30

type job struct {
	n *node.Node
	settings.Cron
}

func (j job) path(file string) string { return j.n.State("crons", j.Name, file) }

func (j job) folder() (string, error) {
	base := j.n.Home
	if j.Project != "" {
		var err error
		base, err = project.Folder(j.n, j.Project)
		if err != nil {
			return "", err
		}
	}
	if filepath.IsAbs(j.Dir) {
		base = j.Dir
	} else {
		base = filepath.Join(base, j.Dir)
	}
	if info, err := os.Stat(base); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%s has no folder %s. Check --dir or run lynk project sync", j.n.Name, base)
	}
	return base, nil
}

func (j job) check() error { return boundedCheck(3*time.Second, j.checkProgram) }

func boundedCheck(limit time.Duration, check func() error) error {
	done := make(chan error, 1)
	go func() { done <- check() }()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		return errors.New("folder or program check timed out")
	}
}

func (j job) checkProgram() error {
	dir, err := j.folder()
	if err != nil {
		return err
	}
	// Ask the same shell that runs the job. Pass the program as data.
	program := strings.Fields(j.Command)
	if len(program) == 0 {
		return errors.New("give a command")
	}
	first := program[0]
	if first[0] == '\'' || first[0] == '"' {
		return nil
	}
	if rest, ok := strings.CutPrefix(first, "~/"); ok {
		first = filepath.Join(j.n.Home, rest)
	}
	if strings.ContainsAny(first, "=$`(;&|<>~") {
		return nil // more than the name of a program: only the shell can tell
	}
	cmd := exec.Command("/bin/sh", "-c", `command -v "$1" >/dev/null`, "sh", first)
	cmd.Dir = dir
	if cmd.Run() != nil {
		return fmt.Errorf("the program is missing or not executable on %s. Check the first word of the command", j.n.Name)
	}
	return nil
}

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
	dir, _ := j.folder()
	return notify.Report(ctx, j.n, notify.Trouble{Key: key, Title: j.Name + " failed on " + j.n.Name, Project: dir, Do: j.OnFail, Readme: j.Readme, Log: fmt.Sprintf("Exit %d. %s\n%s", r.Exit, r.Why, r.Tail)})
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
	defer f.Close()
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
	f.Close()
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

// grace is how long a command has to clean up after its time limit.
var grace = 10 * time.Second

func (j job) execute(r *Run) {
	r.Exit = 1
	dir, err := j.folder()
	if err != nil {
		r.Why = err.Error()
		return
	}
	out, err := os.OpenFile(j.path(r.ID+".log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	log := &output{file: out, err: err}
	if err == nil {
		defer out.Close()
	} else if !errors.Is(err, syscall.ENOSPC) && !errors.Is(err, syscall.EDQUOT) {
		r.Why = err.Error()
		return
	}
	timeout := time.Hour
	if j.Timeout != "" {
		timeout, err = time.ParseDuration(j.Timeout)
		if err != nil || timeout <= 0 {
			r.Why = "invalid timeout"
			return
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", j.Command)
	cmd.Dir = dir
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "LYNK_BY=") && !strings.HasPrefix(v, "LYNK_RUN_ID=") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = grace

	cmd.Stdout, cmd.Stderr = log, log
	err = cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState.Success() {
		err = nil
	}
	if ctx.Err() != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // whatever it started and did not end
	}
	log.flush()
	if ctx.Err() != nil {
		r.Why = "timed out"
		r.Exit = 124
	} else if err != nil {
		r.Why = err.Error()
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() > 0 {
			r.Exit = cmd.ProcessState.ExitCode()
		}
	} else if log.err != nil {
		r.Why = "could not save output"
	} else {
		r.Exit = 0
	}
	if r.Exit != 0 {
		r.Tail = string(log.tail)
	}
}

// Buffer partial lines so credentials split over two writes are still masked.
// Drain excess output and retain the end of a failure even after the file fills.
type output struct {
	file       io.Writer
	line, tail []byte
	size       int
	drop       bool
	privateKey bool
	err        error
}

func (o *output) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		line, rest, done := bytes.Cut(p, []byte{'\n'})
		if len(o.line)+len(line) > 64<<10 {
			o.drop = true
		}
		if !o.drop {
			o.line = append(o.line, line...)
		}
		if done {
			o.line = append(o.line, '\n')
			o.flush()
		}
		p = rest
	}
	return n, nil
}

func (o *output) flush() {
	if bytes.Contains(o.line, []byte("-----BEGIN ")) && bytes.Contains(o.line, []byte("PRIVATE KEY-----")) {
		o.privateKey = true
	}
	data := []byte(notify.Redact(string(o.line)))
	if o.drop {
		data = []byte("[long line omitted]\n")
	}
	if o.privateKey {
		data = []byte("[redacted]\n")
		if bytes.Contains(o.line, []byte("-----END ")) && bytes.Contains(o.line, []byte("PRIVATE KEY-----")) {
			o.privateKey = false
		}
	}
	o.drop = false
	o.line = o.line[:0]
	if o.size < logLimit && o.err == nil {
		n, err := o.file.Write(data[:min(len(data), logLimit-o.size)])
		o.size += n
		o.err = err
	}
	o.tail = append(o.tail, data...)
	if len(o.tail) > 4096 {
		o.tail = o.tail[len(o.tail)-4096:]
	}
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
