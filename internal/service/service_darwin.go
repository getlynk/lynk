package service

import (
	"context"
	"errors"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func normal(s string) string  { return s }
func file(h, n string) string { return filepath.Join(h, "Library/LaunchAgents", n+".plist") }
func render(u Unit, keys []string) string {
	var b strings.Builder
	str := func(s string) { fmt.Fprintf(&b, "<string>%s</string>", html.EscapeString(s)) }
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key>`)
	str(u.Name)
	b.WriteString("<key>ProgramArguments</key><array>")
	for _, s := range u.Argv {
		str(s)
	}
	b.WriteString("</array><key>EnvironmentVariables</key><dict>")
	for _, k := range keys {
		fmt.Fprintf(&b, "<key>%s</key>", k)
		str(u.Env[k])
	}
	b.WriteString("</dict><key>KeepAlive</key><true/><key>RunAtLoad</key><true/>")
	if !u.Group {
		b.WriteString("<key>AbandonProcessGroup</key><true/>")
	}
	if u.Dir != "" {
		b.WriteString("<key>WorkingDirectory</key>")
		str(u.Dir)
	}
	for _, s := range []string{"StandardOutPath", "StandardErrorPath"} {
		b.WriteString("<key>" + s + "</key>")
		str(u.Log)
	}
	return b.String() + "</dict></plist>\n"
}
func domain() string               { return "gui/" + strconv.Itoa(os.Getuid()) }
func reload(context.Context) error { return nil }
func enable(ctx context.Context, u Unit, p string, changed bool) error {
	if e := os.MkdirAll(filepath.Dir(u.Log), 0700); e != nil {
		return e
	}
	s, e := Look(ctx, u.Name)
	if e != nil {
		return e
	}
	if s.Exists && !changed {
		if s.Running {
			return nil
		}
		return Start(ctx, u.Name)
	}
	if s.Exists {
		if e = disable(ctx, u.Name); e != nil {
			return e
		}
	}
	e = bootstrap(ctx, p)
	return e
}
func disable(ctx context.Context, n string) error {
	s, e := Look(ctx, n)
	if e != nil || !s.Exists {
		return e
	}
	_, e = run(ctx, "launchctl", "bootout", domain()+"/"+n)
	if e == nil && s.PID > 0 {
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		for syscall.Kill(s.PID, 0) == nil {
			select {
			case <-ctx.Done():
				return errors.New("the old service is still running. Try again in a moment")
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	return e
}
func action(ctx context.Context, a, n string) error {
	if !valid.MatchString(n) {
		return errors.New("invalid service name")
	}
	if a == "stop" {
		return disable(ctx, n)
	}
	s, e := Look(ctx, n)
	if e != nil {
		return e
	}
	if !s.Exists {
		h, e := os.UserHomeDir()
		if e != nil {
			return e
		}
		e = bootstrap(ctx, file(h, n))
		return e
	}
	args := []string{"launchctl", "kickstart"}
	if a == "restart" {
		if s.PID == os.Getpid() {
			_, e = run(ctx, "launchctl", "kickstart", "-k", domain()+"/"+n)
			return e
		}
		if e := disable(ctx, n); e != nil {
			return e
		}
		return action(ctx, "start", n)
	}
	_, e = run(ctx, append(args, domain()+"/"+n)...)
	return e
}
func looks(ctx context.Context, names []string) (map[string]State, error) {
	return launchStates(ctx, func(name string) (bool, error) { return slices.Contains(names, name), nil }, true)
}
func match(ctx context.Context, accept func(string) (bool, error)) (map[string]State, error) {
	return launchStates(ctx, accept, false)
}
func launchStates(ctx context.Context, accept func(string) (bool, error), details bool) (map[string]State, error) {
	b, e := run(ctx, "launchctl", "list")
	if e != nil {
		return nil, e
	}
	out := map[string]State{}
	for l := range strings.Lines(b) {
		a := strings.Fields(l)
		if len(a) != 3 || a[2] == "Label" {
			continue
		}
		ok, err := accept(a[2])
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		s := State{Exists: true, PID: number(a[0]), Running: number(a[0]) > 0}
		if s.Running {
			v, _ := run(ctx, "ps", "-p", a[0], "-o", "lstart=")
			s.Since, _ = time.ParseInLocation(time.ANSIC, strings.TrimSpace(v), time.Local)
		} else {
			s.Why = "exit " + a[1]
			s.Failed = a[1] != "0"
			// launchctl shows a signal as a negative status. Like systemd, count only
			// the ones that ask a program to stop as a normal end, not a crash or a kill.
			if signal, ok := strings.CutPrefix(a[1], "-"); ok {
				s.Why = "signal " + signal
				s.Failed = !slices.Contains([]string{"1", "2", "13", "15"}, signal)
			}
		}
		if details {
			info, _ := run(ctx, "launchctl", "print", domain()+"/"+a[2])
			for l := range strings.Lines(info) {
				if v, ok := strings.CutPrefix(strings.TrimSpace(l), "runs = "); ok {
					s.Restarts = max(0, number(v)-1)
					break
				}
			}
		}
		out[a[2]] = s
	}
	return out, nil
}
func Logs(ctx context.Context, n string, lines int) (string, error) {
	if !valid.MatchString(n) {
		return "", errors.New("invalid service name")
	}
	h, e := os.UserHomeDir()
	if e != nil {
		return "", e
	}
	path, e := run(ctx, "plutil", "-extract", "StandardOutPath", "raw", file(h, n))
	if e != nil {
		return run(ctx, "log", "show", "--last", "10m", "--predicate", `process == "`+n+`"`, "--style", "compact")
	}
	return run(ctx, "tail", "-n", strconv.Itoa(max(0, lines)), strings.TrimSpace(path))
}

// bootout returns before launchd has released the label.
func bootstrap(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if _, e := run(ctx, "launchctl", "print", domain()); e != nil {
		return errors.New("log in at the Mac screen to start user services. An always-on Mac needs automatic login after a restart")
	}
	for {
		_, e := run(ctx, "launchctl", "bootstrap", domain(), path)
		if e == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return e
		case <-time.After(250 * time.Millisecond):
		}
	}
}
