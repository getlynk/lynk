package site

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
)

// LYNK_TEST_RESTORE_KILL_MS=all go test -timeout 20m -count=1 -v -run '^TestRestoreKillRetry$' ./internal/site
// Set a single delay in milliseconds instead of all to repeat a specific case.
func TestRestoreKillRetry(t *testing.T) {
	slow(t)
	setting := os.Getenv("LYNK_TEST_RESTORE_KILL_MS")
	if setting == "" {
		t.Skip("set LYNK_TEST_RESTORE_KILL_MS to all or 0..170 for real daemon kills")
	}
	testHelper(t)
	if phase := os.Getenv("LYNK_RESTORE_WORKER"); phase != "" {
		restoreWorker(t, phase)
		return
	}
	var delays []int
	if setting == "all" {
		for ms := 0; ms <= 170; ms += 5 {
			delays = append(delays, ms)
		}
		delays = append(delays, 20, 40, 100, 125, 170)
	} else {
		ms, e := strconv.Atoi(setting)
		if e != nil || ms < 0 || ms > 170 {
			t.Fatal("expected all or 0..170")
		}
		delays = []int{ms}
	}
	for _, ms := range delays {
		t.Run(fmt.Sprintf("%dms", ms), func(t *testing.T) { restoreKillRetry(t, ms) })
	}
}

func restoreWorker(t *testing.T, phase string) {
	n, e := node.Open()
	must(t, e)
	m := &manager{Daemon: node.NewDaemon(n), told: Told{}}
	m.Mux.HandleFunc("POST /site/do", m.handle)
	m.Mux.HandleFunc("/site/copy/{name}", m.copy)
	switch phase {
	case "restore":
		m.afterSwap = func(int) error { killWorker(); return nil }
	case "undo":
		delay, e := strconv.Atoi(os.Getenv("LYNK_TEST_RESTORE_KILL_MS"))
		must(t, e)
		go func() {
			for {
				var rec restoreRecord
				if read(n.Data("sites", "demo", journal), &rec) == nil && rec.Helper != "" {
					time.Sleep(time.Duration(delay) * time.Millisecond)
					killWorker()
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
	default:
		t.Fatal("unknown worker phase")
	}
	must(t, m.Serve(t.Context()))
}

func restoreKillRetry(t *testing.T, ms int) {
	nw := threeMachines(t)
	reportTrouble = func(_ context.Context, _ *node.Node, v notify.Trouble) error { t.Log(v.Key, v.Log); return nil }
	j, _ := stackFixture(t, nw)
	write(t, j.path("versions", "1", "version.json"), `{"n":1,"Kind":"stack"}`)
	write(t, j.path("versions", "1", "source", "compose.yaml"), "services: {}")
	row, link := j.path("data", "row"), j.path("data", "link")
	backup := strings.Repeat("x", 32<<10)
	write(t, row, backup)
	must(t, os.Link(row, link))
	j.tell()
	j.unlock()
	nw.call(true, "backup", "demo")
	// Atomic replacement splits the pair. Undo must keep them separate,
	// while restoring the backup must link them again.
	write(t, row, "current")

	check := func(want string) {
		t.Helper()
		a, e := os.Stat(row)
		b, f := os.Stat(link)
		if e != nil || f != nil || os.SameFile(a, b) != (want == backup) || string(fileBytes(row)) != want || string(fileBytes(link)) != backup {
			t.Errorf("wrong contents or link relationship after recovery (journal step %q)", j.record().Step)
		}
	}
	crash := func(phase string, args ...string) {
		t.Helper()
		nw.Stop("two")
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRestoreKillRetry$", "-test.timeout=60s")
		if phase == "undo" && os.Getenv("LYNK_TEST_SLOW_HELPER") != "" {
			defer delayDocker(t, "undoing", "sleep 6")()
		}
		cmd.Env = append(os.Environ(), "TMPDIR="+t.TempDir(), "LYNK_HOME="+j.Home, "LYNK_RESTORE_WORKER="+phase, "LYNK_TEST_RESTORE_KILL_MS="+strconv.Itoa(ms))
		must(t, cmd.Start())
		defer cmd.Process.Kill()
		nw.Wait("restore worker", func() bool { return nw.Node["two"].JSON(t.Context(), "two", "GET", "/look", nil, nil) == nil })
		runSite(t, args...)
		if e := cmd.Wait(); e == nil || cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("missed %s checkpoint: %v", phase, e)
		}
		rec := j.record()
		t.Logf("killed during %s: step=%q helper=%t", phase, rec.Step, rec.Helper != "")
		startHost(nw, "two")
	}
	crash("restore", "restore", "demo")
	crash("undo", "restore", "demo", "--undo")
	recoverSite := func() {
		nw.hosts["two"].cleanPartials()
		check("current")
	}
	recoverSite()
	start := time.Now()
	_, ok := runSite(t, "restore", "demo")
	t.Log("first retry took", time.Since(start))
	if !ok {
		t.Errorf("first retry failed with journal step %q", j.record().Step)
		// Keep the first failure even when another recovery pass works.
		recoverSite()
		nw.call(true, "restore", "demo")
	}
	check(backup)
	nw.call(true, "clean", "demo", "--on", "two")
}
