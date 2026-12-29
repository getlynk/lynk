package service

import (
	"context"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Opt in because this registers a real job in the logged-in user's GUI domain.
func TestRealLaunchAgent(t *testing.T) {
	if testing.Short() {
		t.Skip("runs before a release")
	}
	if os.Getenv("LYNK_TEST_LAUNCHD") != "1" {
		t.Skip("set LYNK_TEST_LAUNCHD=1 in a Mac login session")
	}
	h := t.TempDir()
	t.Setenv("HOME", h)
	ctx := t.Context()
	name := fmt.Sprintf("test.lynk.mac-%d@case:1", time.Now().UnixNano())
	u := Unit{Name: name, Dir: h, Log: h + "/a & b.log", Env: map[string]string{"HOME": h, "CHECK": "a & <b>"}, Argv: []string{"/bin/sh", "-c", `echo "$CHECK $1"; command -v tail; if [ ! -f once ]; then touch once; exit 9; fi; exec /bin/sleep 180`, "job", "it's <ok>"}}
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if e := Remove(c, name); e != nil {
			t.Error(e)
		}
	})
	wait := func(old int) State {
		t.Helper()
		var s State
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
			var e error
			s, e = Look(ctx, name)
			check(e)
			if s.Running && s.PID != old && !s.Since.IsZero() && (old != 0 || s.Restarts > 0) {
				return s
			}
		}
		t.Fatalf("job did not come up: %+v", s)
		return s
	}
	check(Install(ctx, u))
	first := wait(0)
	logs, e := Logs(ctx, name, 4)
	check(e)
	if strings.Count(logs, "a & <b> it's <ok>") != 2 || !strings.Contains(logs, "/tail") {
		t.Fatal("missing output, PATH or escaped arguments")
	}
	check(Restart(ctx, name))
	second := wait(first.PID)
	check(Stop(ctx, name))
	check(Start(ctx, name))
	wait(second.PID)
	check(Remove(ctx, name))
	s, e := Look(ctx, name)
	check(e)
	if s.Exists {
		t.Fatal("still registered")
	}
}

func TestRealLaunchExitStatus(t *testing.T) {
	if testing.Short() {
		t.Skip("runs before a release")
	}
	if os.Getenv("LYNK_TEST_LAUNCHD") != "1" {
		t.Skip("needs a Mac login session")
	}
	h := t.TempDir()
	t.Setenv("HOME", h)
	prefix := fmt.Sprintf("test.lynk.status-%d-", time.Now().UnixNano())
	for suffix, cmd := range map[string]string{"ok": "exit 0", "failed": "exit 7", "signal": "kill -TERM $$", "crash": "kill -ABRT $$", "running": "exec /bin/sleep 90"} {
		name := prefix + suffix
		u := Unit{Name: name, Dir: h, Log: h + "/" + suffix + ".log", Argv: []string{"/bin/sh", "-c", cmd}}
		path := h + "/" + name + ".plist"
		plist := strings.Replace(render(u, nil), "<key>KeepAlive</key><true/>", "", 1)
		if err := os.WriteFile(path, []byte(plist), 0600); err != nil {
			t.Fatal(err)
		}
		if err := bootstrap(t.Context(), path); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := disable(context.Background(), name); err != nil {
				t.Error(err)
			}
		})
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		states, err := Match(t.Context(), []string{prefix + "*"})
		if err != nil {
			t.Fatal(err)
		}
		if len(states) == 5 && states[prefix+"crash"].Failed && states[prefix+"running"].Running && states[prefix+"failed"].Failed && states[prefix+"signal"].Why == "signal 15" && !states[prefix+"signal"].Failed && !states[prefix+"ok"].Failed && !states[prefix+"ok"].Running {
			return
		}
		if time.Now().After(end) {
			t.Fatal(states)
		}
	}
}

func TestRemoveDuringRestart(t *testing.T) {
	if testing.Short() {
		t.Skip("runs before a release")
	}
	if os.Getenv("LYNK_TEST_LAUNCHD") != "1" {
		t.Skip("needs a Mac login session")
	}
	h := t.TempDir()
	t.Setenv("HOME", h)
	name := fmt.Sprintf("test.lynk.remove-%d", time.Now().UnixNano())
	ctx := t.Context()
	u := Unit{Name: name, Dir: h, Log: h + "/log", Argv: []string{"/bin/sh", "-c", `trap 'touch stopping; sleep 1; exit 0' TERM; echo $$ >> pids; while :; do sleep 0.1; done`}}
	t.Cleanup(func() { _ = disable(context.Background(), name) })
	if err := Install(ctx, u); err != nil {
		t.Fatal(err)
	}
	wait := func(path string) {
		t.Helper()
		for end := time.Now().Add(6 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(h + "/" + path); err == nil {
				return
			}
		}
		t.Fatal("missing", path)
	}
	wait("pids")
	done := make(chan error, 1)
	go func() { done <- Remove(ctx, name) }()
	wait("stopping")
	restart := Restart(ctx, name)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s, err := Look(ctx, name)
	if err != nil || s.Exists || s.Running {
		t.Fatal("still registered", s, err, restart)
	}
	if _, err := os.Stat(file(h, name)); !os.IsNotExist(err) {
		t.Fatal("plist remains", err)
	}
	pids, err := os.ReadFile(h + "/pids")
	if err != nil {
		t.Fatal(err)
	}
	for _, pid := range strings.Fields(string(pids)) {
		if n := number(pid); n <= 0 || syscall.Kill(n, 0) == nil {
			t.Fatal("process remains", pid)
		}
	}
}
