package service

import (
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLifecycle(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("PATH", h)
	for _, name := range []string{"systemctl", "loginctl", "journalctl"} {
		if e := os.WriteFile(h+"/"+name, []byte(`#!/bin/sh
echo "$*" >> "$HOME/calls"
case "$2" in
 list-units) echo sample.service; echo other.service;;
 show) printf 'LoadState=loaded\nMainPID=35\nActiveState=active\n';;
esac`), 0700); e != nil {
			t.Fatal(e)
		}
	}
	u := Unit{Name: "sample", Argv: []string{"/a b", "100%", "$HOME"}, Env: map[string]string{"B": "hello world"}}
	for range 2 {
		if e := Install(t.Context(), u); e != nil {
			t.Fatal(e)
		}
	}
	b, _ := os.ReadFile(file(h, u.Name))
	if !strings.Contains(string(b), `ExecStart=:"/a b" "100%%" "$HOME"`) || !strings.Contains(string(b), "KillMode=process") {
		t.Fatal("bad unit")
	}
	grouped := render(Unit{Name: "site", Argv: []string{"/bin/sh", "-c", "true"}, Group: true}, nil)
	if !strings.Contains(grouped, "KillMode=control-group") || !strings.Contains(grouped, "TimeoutStopSec=10") {
		t.Fatal("bad grouped unit", grouped)
	}
	b, _ = os.ReadFile(h + "/calls")
	if strings.Count(string(b), "restart") != 1 {
		t.Fatal("restarted unchanged service")
	}
	m, e := Match(t.Context(), []string{"sam*"})
	if e != nil || len(m) != 1 || m["sample.service"].PID != 35 {
		t.Fatal(m, e)
	}
	for range 2 {
		if e := Remove(t.Context(), u.Name); e != nil {
			t.Fatal(e)
		}
	}
}

// A service that restarts itself while it is removed.
func TestRemoveDuringRestart(t *testing.T) {
	if testing.Short() {
		t.Skip("runs before a release")
	}
	home, e := os.UserHomeDir()
	if e != nil || exec.Command("systemctl", "--user", "show-environment").Run() != nil {
		t.Skip("needs a systemd user session")
	}
	name := "lynk-test-" + strings.ToLower(rand.Text())
	p := file(home, name)
	unit := "[Service]\nTimeoutStopSec=9\nExecStart=/bin/sh -c 'trap \"sleep 1; exit 0\" TERM; while :; do sleep 0.1; done'\n[Install]\nWantedBy=default.target\n"
	if e := os.MkdirAll(filepath.Dir(p), 0755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(unit), 0644); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		exec.Command("systemctl", "--user", "disable", "--now", name).Run()
		os.Remove(p)
		exec.Command("systemctl", "--user", "daemon-reload").Run()
	})
	if out, e := exec.Command("sh", "-c", "systemctl --user daemon-reload && systemctl --user enable --now "+name).CombinedOutput(); e != nil {
		t.Fatal(string(out))
	}
	time.Sleep(300 * time.Millisecond)
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(400 * time.Millisecond)
		exec.Command("systemctl", "--user", "restart", name).Run()
	}()
	if e := Remove(t.Context(), name); e != nil {
		t.Fatal(e)
	}
	<-done
	if s, _ := Look(t.Context(), name); s.Running || s.Exists {
		t.Fatal("still there", s)
	}
}
