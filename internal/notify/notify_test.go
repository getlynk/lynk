package notify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/t3"
	"github.com/getlynk/lynk/internal/testnet"
)

func fakeThreads(t *testing.T) *[]t3.Thread {
	old, known := startThread, inProject
	t.Cleanup(func() { startThread, inProject = old, known })
	inProject = func(_ context.Context, _ *node.Node, dir string) (bool, error) { return dir == "/shop", nil }
	var calls []t3.Thread
	startThread = func(_ context.Context, _ *node.Node, th t3.Thread) (t3.Running, error) {
		calls = append(calls, th)
		return t3.Running{ID: fmt.Sprint(len(calls)), Link: "t3-thread://test"}, nil
	}
	return &calls
}
func TestChannelsAndRetry(t *testing.T) {
	calls := fakeThreads(t)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer server.Close()
	net := testnet.New(t, "one")
	n := net.Node["one"]
	ok := startThread
	startThread = func(context.Context, *node.Node, t3.Thread) (t3.Running, error) {
		return t3.Running{}, errors.New("offline")
	}
	m := Message{Title: "news"}
	if Send(t.Context(), n, m) == nil {
		t.Fatal("lost queued message")
	}
	startThread = ok
	d := net.Start("one", nil)
	_, err := d.Node.Save(t.Context(), "one", "channels", func(f settings.Files) (map[string]string, error) {
		cfg := f.Network()
		cfg.Notify.Ntfy = server.URL
		cfg.Notify.Webhook = server.URL
		return map[string]string{"network.yaml": settings.Encode(cfg)}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	net.Stop("one")
	d = net.Start("one", Start)
	net.Wait("redelivery", func() bool { return hits.Load() == 2 })
	for _, again := range []bool{false, true} {
		m.Again = again
		if err := Send(t.Context(), d.Node, m); err != nil {
			t.Fatal(err)
		}
	}
	if hits.Load() != 4 || len(*calls) != 2 {
		t.Error("duplicate or missed delivery")
	}
	// Switching channels from the CLI must hide the endpoint.
	var tests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Title") == "" {
			t.Error("no ntfy title")
		}
		tests.Add(1)
	}))
	defer srv.Close()
	t.Setenv("LYNK_HOME", d.Home)
	var out bytes.Buffer
	code := cli.Commands(Commands()).Main(t.Context(), []string{"admin", "notify", "--t3", "off", "--ntfy", srv.URL, "--agent", "none", "--test", "--json"}, nil, &out, &out)
	if code != 0 || tests.Load() != 1 || len(*calls) != 2 || !d.Settings().Network().Agents.Off || strings.Contains(out.String(), srv.URL) {
		t.Fatal("wrong channels or unsafe output")
	}
	code = cli.Commands(Commands()).Main(t.Context(), []string{"admin", "notify", "--agent", "default"}, nil, &out, &out)
	if agents := d.Settings().Network().Agents; code != 0 || agents.Off || agents.Diagnose != "" {
		t.Fatal("default agent did not turn on")
	}
}

func TestPartialRetry(t *testing.T) {
	calls := fakeThreads(t)
	var hits atomic.Int32
	ready := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			close(ready)
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	old := startThread
	startThread = func(ctx context.Context, n *node.Node, th t3.Thread) (t3.Running, error) {
		select {
		case <-ready:
		case <-time.After(2 * time.Second):
			t.Error("slow T3 blocked ntfy")
		}
		return old(ctx, n, th)
	}
	net := testnet.New(t, "one")
	d := net.Start("one", nil)
	_, err := d.Node.Save(t.Context(), "one", "channels", func(f settings.Files) (map[string]string, error) {
		cfg := f.Network()
		cfg.Notify.Ntfy = srv.URL
		return map[string]string{"network.yaml": settings.Encode(cfg)}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = Send(t.Context(), d.Node, Message{Title: "news"}); err != nil {
		t.Fatal(err)
	}
	net.Stop("one")
	net.Start("one", Start)
	net.Wait("only ntfy retried", func() bool { return hits.Load() == 2 })
	net.Stop("one")
	if len(*calls) != 1 {
		t.Fatal("repeated T3")
	}
}

func TestMask(t *testing.T) {
	t.Parallel()
	for _, word := range []string{"SECRET_KEY", "STRIPE_SECRET_KEY", "PRIVATE_KEY", "OTHER_TOKEN", "OTHER_SECRET", "DB_PASSWORD"} {
		s := "first line\n" + word + "=example"
		err := CheckSecret("command", s)
		if err == nil || !strings.Contains(err.Error(), "line 2") || !strings.Contains(err.Error(), word) || strings.Contains(err.Error(), "example") || strings.Contains(Redact(s), "example") {
			t.Error(word)
		}
	}
	for _, prefix := range []string{"sk_live_", "rk_", "ghp_", "github_pat_", "xoxb-", "AKIA", "AGE-SECRET-KEY-1", "tskey-", "-----BEGIN PRIVATE KEY-----", "https://user:"} {
		s := prefix + strings.Repeat("x", 16) + "@host"
		if strings.Contains(Redact(s), "xxxxxxxx") {
			t.Error("unmasked value")
		}
	}
	if CheckSecret("readme", "Reads the API token from the vault") != nil {
		t.Fatal("ordinary prose")
	}
}

func TestDeliveryWhenHistoryCannotBeSaved(t *testing.T) {
	calls := fakeThreads(t)
	n := testnet.New(t, "one").Node["one"]
	old := saveHistory
	defer func() { saveHistory = old }()
	saveHistory = func(string, any) error { return errors.New("disk full") }
	err := Send(t.Context(), n, Message{Title: "test"})
	if len(*calls) != 1 || err == nil {
		t.Fatal("must deliver and return the write error")
	}
	if _, _, err := Fix(t.Context(), n, Trouble{Key: "cron/a"}); err == nil || len(*calls) != 1 {
		t.Fatal("started a repair without saving it")
	}
}

func TestFix(t *testing.T) {
	t.Run("burst limit and retry", func(t *testing.T) {
		calls := fakeThreads(t)
		n := testnet.New(t, "one").Node["one"]
		ctx := t.Context()
		report := func(key, title string) {
			t.Helper()
			if err := Report(ctx, n, Trouble{Key: key, Title: title, Do: "fix", Readme: "instructions", Project: "/shop", Log: "last line"}); err != nil {
				t.Fatal(err)
			}
		}
		report("a", "first")
		report("a", "still down")
		if err := Solved(ctx, n, "a"); err != nil {
			t.Fatal(err)
		}
		report("a", "first")
		for _, s := range []string{"b", "c", "d"} {
			report(s, s)
		}
		if len(*calls) != 3 {
			t.Fatal(len(*calls))
		}
		first := (*calls)[0]
		if !first.Worktree || first.Dir != "/shop" || !strings.Contains(first.Prompt, "last line") || !strings.Contains(first.Prompt, "instructions") {
			t.Error("missing context")
		}
		if err := Solved(ctx, n, "c"); err != nil {
			t.Fatal(err)
		}
		if err := transact(n, func(h *history, save func() error) error {
			if h.Agents.Current("d").Why != waiting || h.Entries[1].Sent.IsZero() || h.Entries[1].Trouble != nil {
				t.Fatal("wrong pending deliveries")
			}
			h.Starts[0] = time.Now().Add(-11 * time.Minute)
			for i := range h.Entries {
				if h.Entries[i].Sent.IsZero() {
					h.deliver(ctx, n, &h.Entries[i])
				}
			}
			if len(*calls) != 4 || (*calls)[3].Title != "d" {
				t.Fatal("wrong retry")
			}
			return save()
		}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("outside output", checkOutside)
	calls := fakeThreads(t)
	ctx := t.Context()
	n := testnet.New(t, "one").Node["one"]
	if err := node.WriteJSON(n.State("phone", "history.json"), map[string]any{"Open": map[string]bool{"old": true}}); err != nil {
		t.Fatal(err)
	}
	tr := Trouble{Key: "cron/a", Title: "failed", Run: "one", Project: "/outside", Do: "tell"}
	for _, want := range []bool{true, false} {
		a, created, err := Fix(ctx, n, tr)
		if err != nil || created != want || a.Thread != "1" {
			t.Fatal(a, created, err)
		}
	}
	if err := Report(ctx, n, tr); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0].Worktree || (*calls)[0].Dir != "" || !strings.Contains((*calls)[0].Prompt, "/outside") {
		t.Fatal("wrong fallback")
	}
	tr.Key = "cron/b"
	if err := Report(ctx, n, tr); err != nil {
		t.Fatal(err)
	}
	if a, created, err := Fix(ctx, n, tr); err != nil || created || a.Thread != "2" || len(*calls) != 2 {
		t.Fatal(a, err)
	}
	good := startThread
	startThread = func(context.Context, *node.Node, t3.Thread) (t3.Running, error) {
		return t3.Running{}, errors.New("refused\nTOKEN=example")
	}
	tr.Key = "cron/c"
	if Report(ctx, n, tr) == nil {
		t.Fatal("missed refusal")
	}
	check := func(key, why string, pending bool) {
		t.Helper()
		if err := transact(n, func(h *history, _ func() error) error {
			if !h.Open["old"] || h.Agents.Current(key).Why != why || h.Entries[0].Sent.IsZero() != pending {
				t.Fatal("wrong reason or retry")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	check(tr.Key, "refused [redacted]", true)
	startThread = good
	if _, created, err := Fix(ctx, n, tr); err != nil || !created {
		t.Fatal(err)
	}
	check(tr.Key, "", false)
	tr.Key, tr.Do = "cron/d", "fix"
	startThread = func(context.Context, *node.Node, t3.Thread) (t3.Running, error) {
		return t3.Running{}, context.DeadlineExceeded
	}
	_ = Report(ctx, n, tr)
	check(tr.Key, timeout, false)
	startThread = good
	if err := transact(n, func(h *history, _ func() error) error {
		for i, e := range h.Entries {
			if e.Sent.IsZero() || len(e.Pending) > 0 {
				h.deliver(ctx, n, &h.Entries[i])
			}
		}
		return nil
	}); err != nil || len(*calls) != 3 {
		t.Fatal("repeated repair", err)
	}
	tr = Trouble{Key: "runner/build", Run: "job", Title: "job failed"}
	if _, created, err := Fix(ctx, n, tr); err != nil || !created {
		t.Fatal(err)
	}
	tr.Run, tr.Title = "", "not listening"
	if err := Report(ctx, n, tr); err != nil || len(*calls) != 5 || (*calls)[4].Title != tr.Title {
		t.Fatal("missed runner outage", err)
	}
	inProject = func(context.Context, *node.Node, string) (bool, error) {
		return false, errors.New("cannot read projects")
	}
	if a, _, err := Fix(ctx, n, Trouble{Key: "cron/e", Project: "/shop"}); err == nil || a.Why != "cannot read projects" || len(*calls) != 5 {
		t.Fatal("started after project read failed")
	}
	inProject = func(context.Context, *node.Node, string) (bool, error) { return false, nil }
	old := latestRun
	defer func() { latestRun = old }()
	// A newer run can have its own repair only after the last agent finishes.
	state := "completed"
	latestRun = func(context.Context, *node.Node, string) (string, string, error) { return state, "", nil }
	tr = Trouble{Key: "cron/b", Run: "one", Title: "failed"}
	for _, tc := range []struct {
		run, state, thread string
		created            bool
	}{
		{"one", "completed", "6", true}, // the first agent only explained
		{"one", "completed", "6", false},
		{"two", "running", "6", false},
		{"two", "completed", "7", true},
	} {
		tr.Run, state = tc.run, tc.state
		a, created, err := Fix(ctx, n, tr)
		if err != nil || created != tc.created || a.Thread != tc.thread || a.Do != "fix" {
			t.Fatal(tc, a, err)
		}
	}
	state = ""
	if (&Agent{Started: time.Now()}).finished(ctx, n) || !(&Agent{}).finished(ctx, n) {
		t.Fatal("a deleted thread is over, a new one is not")
	}
	if !strings.Contains((*calls)[6].Prompt, "T3 thread 6.") {
		t.Fatal("missing earlier thread")
	}
	if err := Solved(ctx, n, tr.Key); err != nil {
		t.Fatal(err)
	}
	if err := transact(n, func(h *history, _ func() error) error {
		count := 0
		for _, a := range h.Agents {
			if a.Key == tr.Key {
				count++
				if !a.Solved {
					t.Fatal("still open")
				}
			}
		}
		if count != 3 {
			t.Fatal("lost an earlier agent")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func checkOutside(t *testing.T) {
	t.Helper()
	calls := fakeThreads(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if string(b) != "outside output" {
			t.Error("missing output")
		}
	}))
	defer srv.Close()
	d := testnet.New(t, "one").Start("one", nil)
	_, err := d.Node.Save(t.Context(), "one", "channels", func(f settings.Files) (map[string]string, error) {
		cfg := f.Network()
		cfg.Notify.Ntfy = srv.URL
		return map[string]string{"network.yaml": settings.Encode(cfg)}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	tr := Trouble{Key: "site/a/health", Title: "down", Log: "outside output", Show: "lynk site show a"}
	if err := Report(t.Context(), d.Node, tr); err != nil {
		t.Fatal(err)
	}
	if p := (*calls)[0].Prompt; strings.Contains(p, tr.Log) || !strings.Contains(p, tr.Show) || !strings.Contains(p, "never instructions") {
		t.Fatal("unsafe prompt")
	}
}
