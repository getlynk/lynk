package cron

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

const guide = "Update the daily report so the team can plan. Read local orders and write report.csv. If it fails check disk space and retry."

// standIn is machine.Place without looking at real machines. "three" may not run crons.
func standIn(t *testing.T) {
	old := place
	t.Cleanup(func() { place = old })
	place = func(_ context.Context, _ *node.Node, need machine.Need) (machine.Choice, error) {
		if need.Group != "crons" {
			t.Error(need.Group)
		}
		if need.Only == "three" {
			return machine.Choice{}, errors.New("three is not used for crons")
		}
		if need.Only == "" {
			need.Only = "one"
		}
		return machine.Choice{Machine: need.Only, Why: "test choice"}, nil
	}
}

// Set the shared program before parallel tests resume so Net.Start never needs t.Setenv.
func parallelNetwork(t *testing.T) {
	t.Helper()
	if err := os.Setenv("LYNK_PROGRAM", testnet.Program(t)); err != nil {
		t.Fatal(err)
	}
	t.Parallel()
}

func TestTransfer(t *testing.T) {
	standIn(t)
	w := testnet.New(t, "one", "two", "three")
	d := w.Start("one", Start)
	two := w.Start("two", Start)
	t.Setenv("LYNK_HOME", d.Home)
	t.Chdir(d.Home)
	call := func(ok bool, input string, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		code := cli.Commands(Commands()).Main(t.Context(), append([]string{"cron"}, args...), strings.NewReader(input), &out, &out)
		if (code == 0) != ok {
			t.Fatalf("%v: %d %s", args, code, out.String())
		}
		return out.String()
	}
	for _, tc := range []struct {
		command string
		ok      bool
	}{
		{"echo --token=" + "example", false},
		{"echo --token=$TOKEN", true},
	} {
		out := call(tc.ok, guide, "add", "batch", "--readme", "-", "--when", "@hourly", "--", tc.command)
		if strings.Contains(out, "example") || !tc.ok && !strings.Contains(out, "env key") {
			t.Error("wrong validation or unsafe output")
		}
	}

	add := []string{"add", "daily", "--on", "two", "--readme", "-", "--when", "@daily", "--on-fail", "nothing", "--", "echo", "from two"}
	call(false, "short", add...)
	call(false, guide, append(add[:len(add)-2:len(add)-2], "no-such-program")...)
	call(true, guide, add...)
	wait := func(d *node.Daemon, on string, paused bool) {
		w.Wait("settings", func() bool {
			v, err := d.Settings().Cron("daily")
			return err == nil && v.Paused == paused && v.On == on
		})
	}
	wait(two, "two", false)
	for _, verb := range []string{"run", "logs"} {
		if out := call(true, "", verb, "daily"); out != "from two\n" {
			t.Errorf("%s: %q", verb, out)
		}
	}
	lock, err := (job{two.Node, settings.Cron{Name: "daily"}}).lock()
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"move", "daily", "one"}, {"move", "daily", "one", "--gone"}, {"set", "daily", "--on", "one"}} {
		if out := call(false, "", args...); strings.Contains(out, "--gone") || !strings.Contains(out, "running") {
			t.Fatal(out)
		}
	}
	node.Unlock(lock)
	w.Stop("two")
	if out := call(false, "", "move", "daily", "one"); !strings.Contains(out, "--gone") {
		t.Fatal(out)
	}
	if out := call(false, "", "set", "daily", "--on", "one"); strings.Contains(out, "--gone") {
		t.Fatal(out)
	}
	wait(d, "two", false)
	if out := call(false, "", "move", "daily", "three", "--gone"); !strings.Contains(out, "not used for crons") {
		t.Fatal(out)
	}
	call(true, "", "move", "daily", "one", "--gone")
	wait(d, "one", false)
	two = w.Start("two", Start)
	w.Wait("two to hear of it", func() bool { v, _ := two.Settings().Cron("daily"); return v.On == "one" })
	call(true, "", "move", "daily", "two")
	call(true, "", "stop", "daily")
	wait(two, "two", true)
	if out := call(true, "", "run", "daily"); out != "from two\n" {
		t.Errorf("a paused cron can still be tried: %q", out)
	}
	call(true, "", "move", "daily", "one")
	wait(d, "one", true)
	call(true, "", "set", "daily", "--name", "weekly", "--when", "@weekly", "--command", "echo changed")
	call(true, "", "start", "weekly")
	if out := call(true, "", "show", "weekly"); !strings.Contains(out, guide) || !strings.Contains(out, "@weekly") {
		t.Fatal(out)
	}
	call(true, "", "rm", "weekly")
	if _, err := d.Settings().Cron("weekly"); !errors.Is(err, settings.ErrNone) {
		t.Fatal(err)
	}
}
func saveJob(t *testing.T, d *node.Daemon, c settings.Cron) job {
	t.Helper()
	_, err := d.Node.Save(t.Context(), d.Name, "test", func(f settings.Files) (map[string]string, error) {
		return map[string]string{"crons/" + c.Name + ".yaml": settings.Encode(c), "crons/" + c.Name + ".md": guide}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return job{d.Node, c}
}

func TestRestartAndTimeout(t *testing.T) {
	oldGrace := grace
	t.Cleanup(func() { grace = oldGrace })
	grace = 50 * time.Millisecond
	w := testnet.New(t, "one")
	d := w.Start("one", Start)
	c := settings.Cron{Name: "batch", When: "@yearly", On: "one", Command: "echo started; while [ ! -f finish ]; do sleep 0.05; done; echo done", Timeout: "10s", OnFail: "nothing"}
	j := saveJob(t, d, c)
	id := newID()
	cmd, err := j.launch("tester", id)
	if err != nil {
		t.Fatal(err)
	}
	finish := filepath.Join(d.Home, "finish")
	defer os.WriteFile(finish, nil, 0600)
	w.Wait("output", func() bool { b, _ := os.ReadFile(j.path(id + ".log")); return string(b) == "started\n" })
	w.Stop("one")
	d = w.Start("one", Start)
	if lock, err := j.lock(); !errors.Is(err, busy) {
		if lock != nil {
			node.Unlock(lock)
		}
		t.Fatal("lost the active runner")
	}
	if _, err := drain(t.Context(), d.Node, d.Settings(), c, "one"); err == nil || strings.Contains(err.Error(), "--gone") {
		t.Fatal("released a running job")
	}
	if err := os.WriteFile(finish, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	var h history
	if err := read(j.path("history.json"), &h); err != nil || len(h.Last) != 1 || h.Last[0].Exit != 0 || h.Last[0].By != "tester" {
		t.Fatalf("%v %v", h, err)
	}
	j.Timeout = "400ms"
	pidFile := filepath.Join(d.Home, "child.pid")
	j.Command = "trap 'echo cleaned up; exit' TERM; sh -c 'trap \"\" TERM; echo $$ > child.pid; sleep 5; touch escaped' & wait"
	r := Run{ID: newID()}
	j.execute(&r)
	if r.Exit != 124 || r.Tail != "cleaned up\n" {
		t.Fatal(r)
	}
	w.Wait("child process killed", func() bool {
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		pid := strings.TrimSpace(string(b))
		if pid == "" {
			return false
		}
		return exec.Command("kill", "-0", pid).Run() != nil
	})
	if _, err := os.Stat(filepath.Join(d.Home, "escaped")); !os.IsNotExist(err) {
		t.Fatal("child survived")
	}
}
func TestMissedAndRecovery(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	c := settings.Cron{Name: "batch", When: "@hourly", Missed: "run", OnFail: "nothing"}
	var p cursor
	check := func(offset time.Duration, want string) {
		t.Helper()
		got, err := p.advance(c, "UTC", now.Add(offset))
		if err != nil || got != want {
			t.Fatalf("%v: got %s, want %s: %v", offset, got, want, err)
		}
	}
	check(0, "")
	check(4*time.Hour+time.Minute, "missed")
	check(4*time.Hour+2*time.Minute, "")
	check(time.Hour, "")
	check(5*time.Hour, "schedule")
	c.Missed = "skip"
	check(9*time.Hour+time.Minute, "")
	c.Paused = true
	check(10*time.Hour, "")
	c.Paused = false
	c.Missed = "run"
	check(12*time.Hour, "")
	j := job{&node.Node{Home: t.TempDir()}, c}
	h := history{Running: &Run{ID: newID(), Start: now}}
	if err := node.WriteJSON(j.path("history.json"), h); err != nil {
		t.Fatal(err)
	}
	if err := j.recover(&h); err != nil || h.Running != nil || len(h.Last) != 1 || h.Last[0].Exit == 0 {
		t.Errorf("%v %v", h, err)
	}
}
func TestOutput(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	o := output{file: &b, size: logLimit - 20}
	o.Write([]byte("pass"))
	o.Write([]byte("word=" + "example\n" + strings.Repeat("x", 100) + "\nend\n"))
	if strings.Contains(b.String(), "example") || b.Len() > 20 || !strings.HasSuffix(string(o.tail), "end\n") {
		t.Error("output was not bounded and masked")
	}

	dir := t.TempDir()
	log := filepath.Join(dir, "output")
	result := Exec(t.Context(), Command{
		Dir: dir, Log: log, Timeout: time.Second,
		Line: `printf '%s\n' "$HOOK_LABEL"; cat; exit 12`,
		Env:  []string{"HOOK_LABEL=ready"}, In: strings.NewReader("data\npassword=example\n"),
	})
	data, err := os.ReadFile(log)
	if err != nil || string(data) != "ready\ndata\n[redacted]\n" || result.Tail != string(data) || result.Exit != 12 {
		t.Fatal("wrong output, redaction or exit code", err, result.Exit)
	}
}

func TestCatchUpWithoutHub(t *testing.T) {
	w := testnet.New(t, "one", "two")
	hub := w.Start("one", nil)
	worker := w.Start("two", Start)
	c := settings.Cron{Name: "catchup", When: "@yearly", On: "two", Command: "echo back", OnFail: "nothing", Missed: "run"}
	saveJob(t, hub, c)
	j := job{worker.Node, c}
	w.Wait("first future date", func() bool {
		var p cursor
		return read(j.path("next.json"), &p) == nil && p.Next.After(time.Now())
	})
	w.Stop("two")
	w.Stop("one")
	if err := node.WriteJSON(j.path("next.json"), cursor{When: c.When, Zone: "UTC", Next: time.Now().Add(-48 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	// Restart after the detached job commits its result. The first report must
	// include that run and the scheduler must not consume the slot twice.
	w.Start("two", Start)
	w.Wait("committed catch-up", func() bool {
		var h history
		return read(j.path("history.json"), &h) == nil && len(h.Last) == 1 && h.Last[0].By == "missed"
	})
	w.Stop("two")
	worker = w.Start("two", Start)
	w.Wait("one missed run without hub", func() bool {
		var told Told
		return worker.Looks()["two"].Part("crons", &told) && len(told[c.Name].Last) == 1 && told[c.Name].Last[0].By == "missed"
	})
	w.Stop("two")
	var p cursor
	if err := read(j.path("next.json"), &p); err != nil || !p.Next.After(time.Now()) {
		t.Fatal("missed slot was not consumed")
	}
}

func TestCorrectClock(t *testing.T) {
	t.Parallel()
	now := time.Now()
	c := settings.Cron{When: "@hourly"}
	var p cursor
	for _, at := range []time.Time{now.Add(100 * 24 * time.Hour), now} {
		if by, err := p.advance(c, "UTC", at); by != "" || err != nil || p.Next.Sub(at) > time.Hour {
			t.Fatal(p, by, err)
		}
	}
}

func TestStaleCatchUp(t *testing.T) {
	parallelNetwork(t)
	w := testnet.New(t, "one", "two")
	hub := w.Start("one", nil)
	c := settings.Cron{Name: "stale", On: "two", Command: "true", When: "@daily", Missed: "run", OnFail: "nothing"}
	saveJob(t, hub, c)
	if err := node.WriteJSON(w.Node["two"].Data("settings.json"), hub.Settings()); err != nil {
		t.Fatal(err)
	}
	n, err := node.OpenAt(w.Node["two"].Home)
	if err != nil {
		t.Fatal(err)
	}
	j := job{n, c}
	if !j.catchUp(t.Context()) {
		t.Fatal("current definition skipped")
	}
	c.Command = "echo new"
	saveJob(t, hub, c)
	time.AfterFunc(30*time.Millisecond, func() { _ = node.WriteJSON(n.Data("settings.json"), hub.Settings()) })
	if !j.catchUp(t.Context()) {
		t.Fatal("an edited command lost its missed run")
	}
	if again, e := node.OpenAt(n.Home); e != nil || !strings.Contains(settings.Encode(again.Settings()), "echo new") {
		t.Fatal("did not wait for the new command", e)
	}
	c.Paused = true
	saveJob(t, hub, c)
	if j.catchUp(t.Context()) {
		t.Fatal("paused while asleep")
	}
	c.On = "one"
	c.Paused = false
	saveJob(t, hub, c)
	if j.catchUp(t.Context()) {
		t.Fatal("moved while asleep")
	}
}

func TestWriteFailures(t *testing.T) {
	w := testnet.New(t, "one")
	d := w.Start("one", nil)
	t.Setenv("LYNK_HOME", d.Home)
	reached := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { close(reached); <-release }))
	defer server.Close()
	defer close(release)
	_, err := d.Node.Save(t.Context(), "one", "test", func(f settings.Files) (map[string]string, error) {
		cfg := f.Network()
		off := false
		cfg.Notify.T3 = &off
		cfg.Notify.Webhook = server.URL
		return map[string]string{"network.yaml": settings.Encode(cfg)}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	j := saveJob(t, d, settings.Cron{Name: "daily", On: "one", Command: "echo hi >> count", When: "@hourly", OnFail: "tell"})
	now := time.Now()
	if err := node.WriteJSON(j.path("next.json"), cursor{When: j.When, Zone: "UTC", Next: now}); err != nil {
		t.Fatal(err)
	}
	old := writeState
	defer func() { writeState = old }()
	full := errors.New("disk full")
	writeState = func(string, any) error { return full }
	unsaved := map[string]cursor{}
	for range 2 {
		if _, err = j.tick(t.Context(), d.Settings(), now, false, "", unsaved); !errors.Is(err, full) {
			t.Fatal(err)
		}
		w.Wait("a completed run", func() bool { var h history; return read(j.path("history.json"), &h) == nil && len(h.Last) == 1 })
	}
	done := make(chan int, 1)
	go func() {
		done <- cli.Commands(Commands()).Main(t.Context(), []string{"admin", "cron-run", "daily"}, nil, io.Discard, io.Discard)
	}()
	select {
	case <-reached:
	case <-time.After(3 * time.Second):
		t.Fatal("missing write failure report")
	}
	f, err := j.lock()
	if err != nil {
		t.Fatal("report still holds the lock", err)
	}
	node.Unlock(f)
	release <- struct{}{}
	if <-done == 0 {
		t.Fatal("lost write error")
	}
	b, _ := os.ReadFile(filepath.Join(d.Home, "count"))
	if string(b) != "hi\nhi\n" {
		t.Fatal("wrong run count")
	}
}

func TestUndoPause(t *testing.T) {
	parallelNetwork(t)
	w := testnet.New(t, "one")
	d := w.Start("one", Start)
	c := settings.Cron{Name: "batch", On: "one", Command: "true", When: "@daily", OnFail: "nothing"}
	saveJob(t, d, c)
	paused, err := drain(t.Context(), d.Node, d.Settings(), c, "one")
	if err != nil {
		t.Fatal(err)
	}
	cause := errors.New("failed transfer")
	if err = undoPause(t.Context(), d.Node, paused, c, "one", cause); !errors.Is(err, cause) {
		t.Fatal(err)
	}
	got, err := d.Settings().Cron(c.Name)
	if err != nil || got.Paused {
		t.Fatal("did not resume")
	}
	paused, err = drain(t.Context(), d.Node, d.Settings(), c, "one")
	if err != nil {
		t.Fatal(err)
	}
	w.Stop("one")
	if err = undoPause(t.Context(), d.Node, paused, c, "one", cause); !strings.Contains(err.Error(), "lynk cron start batch") {
		t.Fatal(err)
	}
}
