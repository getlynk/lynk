package notify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

func fakeThreads(t *testing.T) (*[]t3.Thread, *int) {
	old, send := startThread, sendThread
	t.Cleanup(func() { startThread, sendThread = old, send })
	var calls []t3.Thread
	joined := 0
	startThread = func(_ context.Context, _ *node.Node, th t3.Thread) (t3.Running, error) {
		calls = append(calls, th)
		return t3.Running{ID: fmt.Sprint(len(calls))}, nil
	}
	sendThread = func(_ context.Context, _ *node.Node, id, text string) error {
		if id != "3" || text == "" {
			t.Error("missing summary")
		}
		joined++
		return nil
	}
	return &calls, &joined
}
func TestStreakAndBurst(t *testing.T) {
	calls, joined := fakeThreads(t)
	n := testnet.New(t, "one").Node["one"]
	ctx := t.Context()
	report := func(key, title string) {
		t.Helper()
		if err := Report(ctx, n, Trouble{Key: key, Title: title, Do: "fix", Readme: "instructions", Project: "folder", Log: "last line"}); err != nil {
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
	if len(*calls) != 3 || *joined != 2 {
		t.Fatal(len(*calls), *joined)
	}
	first := (*calls)[0]
	if !first.Worktree || first.Dir != "folder" || !strings.Contains(first.Prompt, "last line") || !strings.Contains(first.Prompt, "instructions") {
		t.Error("missing context")
	}
}
func TestChannelsAndRetry(t *testing.T) {
	calls, _ := fakeThreads(t)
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
}

func TestAdminChannels(t *testing.T) {
	calls, _ := fakeThreads(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Title") == "" {
			t.Error("no ntfy title")
		}
		hits.Add(1)
	}))
	defer srv.Close()
	w := testnet.New(t, "one")
	d := w.Start("one", nil)
	t.Setenv("LYNK_HOME", d.Home)
	var out bytes.Buffer
	code := cli.Commands(Commands()).Main(t.Context(), []string{"admin", "notify", "--t3", "off", "--ntfy", srv.URL, "--agent", "none", "--test", "--json"}, nil, &out, &out)
	if code != 0 || hits.Load() != 1 || len(*calls) != 0 || !d.Settings().Network().Agents.Off || strings.Contains(out.String(), srv.URL) {
		t.Fatal("wrong channels or unsafe output")
	}
	code = cli.Commands(Commands()).Main(t.Context(), []string{"admin", "notify", "--agent", "default"}, nil, &out, &out)
	if agents := d.Settings().Network().Agents; code != 0 || agents.Off || agents.Diagnose != "" {
		t.Fatal("default agent did not turn on")
	}
}

func TestPartialRetry(t *testing.T) {
	calls, _ := fakeThreads(t)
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
	calls, _ := fakeThreads(t)
	n := testnet.New(t, "one").Node["one"]
	old := saveHistory
	defer func() { saveHistory = old }()
	saveHistory = func(string, any) error { return errors.New("disk full") }
	err := Send(t.Context(), n, Message{Title: "test"})
	if len(*calls) != 1 || err == nil {
		t.Fatal("must deliver and return the write error")
	}
}
