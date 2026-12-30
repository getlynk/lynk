// Package service keeps programs of LYNK running: systemd user units on Linux, LaunchAgents on macOS.
package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/getlynk/lynk/internal/node"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Unit is a program that starts with the machine and is started again when it ends.
type Unit struct {
	Name  string // "lynk", "lynk-gateway", "lynk-site-NAME"
	About string
	Argv  []string
	Dir   string
	Env   map[string]string
	Log   string // file on macOS; Linux has the journal
	Group bool   // stop the whole process group with the service
}

type State struct {
	Exists, Running bool
	PID             int
	Since           time.Time
	Restarts        int
	Why             string // why it does not run
	Failed          bool   // it ended badly, or waits to try again after that
	Unclear         bool   // it is on its way up or down
}

var valid = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_.:@-]*$")

func run(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, args[0], args[1:]...)
	c.Env = append(os.Environ(), "LC_ALL=C")
	b, e := c.Output()
	if e != nil {
		if x := new(exec.ExitError); errors.As(e, &x) && len(bytes.TrimSpace(x.Stderr)) > 0 {
			return "", fmt.Errorf("%s: %w: %s", strings.Join(args[:min(3, len(args))], " "), e, bytes.TrimSpace(x.Stderr))
		}
		return "", fmt.Errorf("%s: %w", strings.Join(args[:min(3, len(args))], " "), e)
	}
	return string(b), nil
}
func number(s string) int { i, _ := strconv.Atoi(s); return i }
func Install(ctx context.Context, u Unit) error {
	if len(u.Argv) > 0 && !filepath.IsAbs(u.Argv[0]) {
		program, e := exec.LookPath(u.Argv[0])
		if e != nil {
			return e
		}
		u.Argv = slices.Clone(u.Argv)
		u.Argv[0] = program
	}
	if !valid.MatchString(u.Name) || len(u.Argv) == 0 || !filepath.IsAbs(u.Argv[0]) || strings.ContainsAny(u.Dir+u.About, "\r\n") {
		return errors.New("give the service a name and an absolute program path")
	}
	for k, v := range u.Env {
		if !regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]*$").MatchString(k) || strings.ContainsAny(v, "\r\n") {
			return errors.New("invalid environment variable")
		}
	}
	home, e := os.UserHomeDir()
	if e != nil {
		return e
	}
	path := file(home, u.Name)
	if u.Log == "" {
		u.Log = filepath.Join(home, "Library/Logs", u.Name+".log")
	}
	data := []byte(render(u, slices.Sorted(maps.Keys(u.Env))))
	old, e := os.ReadFile(path)
	if e != nil && !os.IsNotExist(e) {
		return e
	}
	changed := !bytes.Equal(old, data)
	if changed {
		if e = node.WriteFile(path, data); e != nil {
			return e
		}
	}
	return enable(ctx, u, path, changed)
}
func Remove(ctx context.Context, name string) error {
	if !valid.MatchString(name) {
		return errors.New("invalid service name")
	}
	h, e := os.UserHomeDir()
	if e != nil {
		return e
	}
	p := file(h, name)
	if _, e = os.Stat(p); os.IsNotExist(e) {
		return nil
	}
	if e = disable(ctx, name); e != nil {
		return e
	}
	if e = os.Remove(p); e != nil {
		return e
	}
	if e = reload(ctx); e != nil {
		return e
	}
	if s, e := Look(ctx, name); e == nil && s.Running { // a restart got in before the file was gone
		return Stop(ctx, name)
	}
	return nil
}
func Start(ctx context.Context, name string) error   { return action(ctx, "start", name) }
func Stop(ctx context.Context, name string) error    { return action(ctx, "stop", name) }
func Restart(ctx context.Context, name string) error { return action(ctx, "restart", name) }
func Match(ctx context.Context, patterns []string) (map[string]State, error) {
	out := map[string]State{}
	if len(patterns) == 0 {
		return out, nil
	}
	return match(ctx, func(n string) (bool, error) {
		for _, p := range patterns {
			ok, e := filepath.Match(normal(p), normal(n))
			if e != nil {
				return false, e
			}
			if ok && valid.MatchString(n) {
				return true, nil
			}
		}
		return false, nil
	})
}

func Pattern(p string) error { _, e := filepath.Match(p, ""); return e }

func Look(ctx context.Context, name string) (State, error) {
	if !valid.MatchString(name) {
		return State{}, errors.New("invalid service name")
	}
	all, e := looks(ctx, []string{name})
	if e != nil {
		return State{}, e
	}
	return all[name], nil
}
