package cron

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/project"
)

// Command is what a cron and a hook have in common: a line for the shell, in a folder, with an end.
type Command struct {
	Dir, Line string
	Timeout   time.Duration
	Env       []string  // more than the environment of LYNK
	In        io.Reader // nil: nothing
	Log       string    // a new file. It gets the output, masked and at most 5 MB
}

// Result of a command. Storage problems are in Why with Exit 1.
type Result struct {
	Exit int
	Why  string
	Tail string // the last of the output, only of a failure
}

const logLimit = 5 << 20

// Folder resolves a command's directory on the machine that will run it.
func Folder(n *node.Node, projectName, dir string) (string, error) {
	base := n.Home
	if projectName != "" {
		var err error
		base, err = project.Folder(n, projectName)
		if err != nil {
			return "", err
		}
	}
	if filepath.IsAbs(dir) {
		base = dir
	} else {
		base = filepath.Join(base, dir)
	}
	if info, err := os.Stat(base); err != nil || !info.IsDir() {
		return "", node.Fix("project_missing", fmt.Sprintf("%s has no folder %s. Check --dir", n.Name, base), "lynk project sync --on "+n.Name, false)
	}
	return base, nil
}

// Check checks a proposed command before it is saved.
func Check(n *node.Node, projectName, dir, line string) error {
	return boundedCheck(3*time.Second, func() error {
		folder, err := Folder(n, projectName, dir)
		if err != nil {
			return err
		}
		return checkProgram(folder, line, n.Home, n.Name)
	})
}

// Prepare resolves a saved command against the current project and machine.
func Prepare(n *node.Node, projectName, dir, line, timeout string) (Command, error) {
	folder, err := Folder(n, projectName, dir)
	if err != nil {
		return Command{}, err
	}
	limit := time.Hour
	if timeout != "" {
		limit, err = time.ParseDuration(timeout)
		if err != nil || limit <= 0 {
			return Command{}, errors.New("invalid timeout")
		}
	}
	return Command{Dir: folder, Line: line, Timeout: limit}, nil
}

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

func checkProgram(dir, line, home, machine string) error {
	// Ask the same shell that runs the job. Pass the program as data.
	program := strings.Fields(line)
	if len(program) == 0 {
		return errors.New("give a command")
	}
	first := program[0]
	if first[0] == '\'' || first[0] == '"' {
		return nil
	}
	if rest, ok := strings.CutPrefix(first, "~/"); ok {
		first = filepath.Join(home, rest)
	}
	if strings.ContainsAny(first, "=$`(;&|<>~") {
		return nil // more than the name of a program: only the shell can tell
	}
	cmd := exec.Command("/bin/sh", "-c", `command -v "$1" >/dev/null`, "sh", first)
	cmd.Dir = dir
	if cmd.Run() != nil {
		return fmt.Errorf("the program is missing or not executable on %s. Check the first word of the command", machine)
	}
	return nil
}

// grace is how long a command has to clean up after its time limit.
var grace = 10 * time.Second

// Exec runs a command in its own process group. It drains output even when
// the log fills, so a failing disk cannot leave a command blocked on a pipe.
func Exec(ctx context.Context, c Command) Result {
	r := Result{Exit: 1}
	if c.Timeout <= 0 {
		r.Why = "invalid timeout"
		return r
	}
	out, err := os.OpenFile(c.Log, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	log := &output{file: out, err: err}
	if err == nil {
		defer out.Close()
	} else if !errors.Is(err, syscall.ENOSPC) && !errors.Is(err, syscall.EDQUOT) {
		r.Why = err.Error()
		return r
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", c.Line)
	cmd.Dir, cmd.Stdin = c.Dir, c.In
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "LYNK_BY=") && !strings.HasPrefix(v, "LYNK_RUN_ID=") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(cmd.Env, c.Env...)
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
	return r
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
