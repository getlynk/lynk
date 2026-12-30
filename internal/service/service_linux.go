package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func normal(s string) string  { return strings.TrimSuffix(s, ".service") }
func file(h, n string) string { return filepath.Join(h, ".config/systemd/user", normal(n)+".service") }
func render(u Unit, keys []string) string {
	pct := func(s string) string { return strings.ReplaceAll(s, "%", "%%") }
	var b strings.Builder
	kill := "process"
	stop := ""
	if u.Group {
		kill = "control-group"
		stop = "TimeoutStopSec=10\n"
	}
	fmt.Fprintf(&b, "[Unit]\nDescription=%s\n[Service]\nType=simple\nKillMode=%s\n%sRestart=always\nRestartSec=4\n", pct(u.About), kill, stop)
	if u.Dir != "" {
		fmt.Fprintf(&b, "WorkingDirectory=%s\n", pct(u.Dir))
	}
	for _, k := range keys {
		fmt.Fprintf(&b, "Environment=%s\n", strconv.Quote(pct(k+"="+u.Env[k])))
	}
	b.WriteString("ExecStart=:")
	for i, a := range u.Argv {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(strconv.Quote(pct(a)))
	}
	return b.String() + "\n[Install]\nWantedBy=default.target\n"
}
func ctl(ctx context.Context, a ...string) (string, error) {
	return run(ctx, append([]string{"systemctl", "--user"}, a...)...)
}
func reload(ctx context.Context) error { _, e := ctl(ctx, "daemon-reload"); return e }
func enable(ctx context.Context, u Unit, p string, changed bool) error {
	linger, _ := run(ctx, "loginctl", "show-user", strconv.Itoa(os.Getuid()), "-p", "Linger", "--value")
	lingers := strings.TrimSpace(linger) == "yes"
	if !changed && lingers {
		if s, e := Look(ctx, u.Name); e == nil && s.Running {
			if _, err := ctl(ctx, "is-enabled", normal(u.Name)+".service"); err == nil {
				return nil
			}
		}
	}
	// Changing it can be refused over SSH, also when nothing would change.
	if !lingers {
		if _, e := run(ctx, "loginctl", "--no-ask-password", "enable-linger", strconv.Itoa(os.Getuid())); e != nil {
			return errors.New("enable lingering with sudo loginctl enable-linger $USER")
		}
	}
	if e := reload(ctx); e != nil {
		return e
	}
	if e := action(ctx, "enable", u.Name); e != nil {
		return e
	}
	if changed {
		return Restart(ctx, u.Name)
	}
	return Start(ctx, u.Name)
}
func disable(ctx context.Context, n string) error {
	return stop(ctx, "disable", "--now", normal(n)+".service")
}

// stop asks again when a restart that came in between cancelled it.
func stop(ctx context.Context, a ...string) error {
	for try := 1; ; try++ {
		_, e := ctl(ctx, a...)
		if e == nil || try == 5 || !strings.Contains(e.Error(), "canceled") {
			return e
		}
	}
}
func action(ctx context.Context, a, n string) error {
	if !valid.MatchString(n) {
		return errors.New("invalid service name")
	}
	if a == "stop" {
		return stop(ctx, a, normal(n)+".service")
	}
	_, e := ctl(ctx, a, normal(n)+".service")
	return e
}
func looks(ctx context.Context, names []string) (map[string]State, error) {
	args := []string{"show", "-p", "Id,LoadState,ActiveState,SubState,MainPID,NRestarts,ActiveEnterTimestamp,Result"}
	for _, n := range names {
		args = append(args, normal(n)+".service")
	}
	b, e := ctl(ctx, args...)
	if e != nil {
		return nil, e
	}
	out := map[string]State{}
	blocks := strings.Split(strings.TrimSpace(b), "\n\n")
	if len(blocks) != len(names) {
		return nil, errors.New("systemd did not answer for every service")
	}
	for i, block := range blocks { // in the order of the question
		vals := map[string]string{}
		for l := range strings.Lines(block) {
			k, v, _ := strings.Cut(strings.TrimSpace(l), "=")
			vals[k] = v
		}
		if vals["LoadState"] != "loaded" {
			continue
		}
		state, result := vals["ActiveState"], vals["Result"]
		s := State{Exists: true, Running: state == "active", PID: number(vals["MainPID"]), Restarts: number(vals["NRestarts"])}
		s.Since, _ = time.ParseInLocation("Mon 2006-01-02 15:04:05 MST", vals["ActiveEnterTimestamp"], time.Local)
		s.Failed = state == "failed" || vals["SubState"] == "auto-restart" && result != "success"
		s.Unclear = !s.Failed && !s.Running && state != "inactive"
		if !s.Running {
			s.Why = state
			if result != "" && result != "success" {
				s.Why = result
			}
		}
		out[names[i]] = s
	}
	return out, nil
}
func Logs(ctx context.Context, n string, lines int) (string, error) {
	if !valid.MatchString(n) {
		return "", errors.New("invalid service name")
	}
	return run(ctx, "journalctl", "--user", "--no-pager", "-o", "cat", "-n", strconv.Itoa(max(0, lines)), "-u", normal(n)+".service")
}
func match(ctx context.Context, accept func(string) (bool, error)) (map[string]State, error) {
	b, e := ctl(ctx, "list-units", "--all", "--type=service", "--no-legend", "--plain", "--no-pager")
	if e != nil {
		return nil, e
	}
	var out []string
	for l := range strings.Lines(b) {
		if a := strings.Fields(l); len(a) > 0 {
			ok, err := accept(a[0])
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, a[0])
			}
		}
	}
	if len(out) == 0 {
		return map[string]State{}, nil
	}
	return looks(ctx, out)
}
