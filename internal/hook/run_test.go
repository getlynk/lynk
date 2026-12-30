package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

const hookReadme = "When a release arrives, read the tag from standard input and record it locally. Check disk space after failures."

// Leave a committed claim with no owner, as if the process were killed
// between claiming the delivery and starting the command.
func TestAbandonedClaims(t *testing.T) {
	w := testnet.New(t, "one")
	n := w.Node["one"]
	t.Setenv("LYNK_HOME", n.Home)
	h := settings.Hook{Name: "ship", ID: randomID(), On: n.Name, Verify: "standard", Command: "cat >> count", OnFail: "nothing"}
	f := n.Settings()
	f.Data["hooks/ship.yaml"] = settings.Encode(h)
	f.Data["hooks/ship.md"] = hookReadme
	if err := node.WriteJSON(n.Data("settings.json"), f); err != nil {
		t.Fatal(err)
	}
	q := testQueue(t, n)
	start := func() int {
		return cli.Commands(Commands()).Main(t.Context(), []string{"admin", "hook-run", "ship"}, nil, io.Discard, io.Discard)
	}
	for i, id := range []string{"once", "twice"} {
		if err := put(q, h, id); err != nil {
			t.Fatal(err)
		}
		for range i + 1 {
			if _, _, err := q.claim(h.ID); err != nil {
				t.Fatal(err)
			}
		}
		if code := start(); code != 0 {
			t.Fatal(code)
		}
		s, err := q.state(h.ID)
		if err != nil || s.Running != nil || s.Waiting != 0 || len(s.Last) != i+1 || s.Last[0].Try != 2 || s.Last[0].Exit != i {
			t.Fatal(err, s)
		}
	}
	if b, err := os.ReadFile(filepath.Join(n.Home, "count")); err != nil || string(b) != "once" {
		t.Fatal("wrong retry count", err)
	}
	if _, err := q.Exec("CREATE TRIGGER fail BEFORE UPDATE OF ended ON runs BEGIN SELECT RAISE(FAIL,'disk full'); END"); err != nil {
		t.Fatal(err)
	}
	if err := put(q, h, "failed"); err != nil {
		t.Fatal(err)
	}
	if code := start(); code == 0 {
		t.Fatal("ignored a failed write")
	}
	if _, err := q.Exec("DROP TRIGGER fail"); err != nil {
		t.Fatal(err)
	}
	q.Close()
	q = testQueue(t, n)
	if err := put(q, h, "another"); !errors.Is(err, errStopped) {
		t.Fatal("accepted after a lost result", err)
	}
	if _, _, err := q.claim(h.ID); !errors.Is(err, errStopped) {
		t.Fatal("claimed after a lost result", err)
	}
}

func TestFailureNotice(t *testing.T) {
	w := testnet.New(t, "one")
	n := w.Node["one"]
	t.Setenv("LYNK_HOME", n.Home)
	messages := make(chan []byte, 2)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { b, _ := io.ReadAll(r.Body); messages <- b }))
	defer server.Close()
	h := settings.Hook{Name: "ship", ID: randomID(), On: n.Name, Verify: "url", Command: "cat; echo outside-command; exit 7", OnFail: "tell"}
	f := n.Settings()
	network := f.Network()
	off := false
	network.Notify = settings.Notify{T3: &off, Webhook: server.URL}
	f.Data["network.yaml"] = settings.Encode(network)
	f.Data["hooks/ship.yaml"] = settings.Encode(h)
	f.Data["hooks/ship.md"] = hookReadme
	if err := node.WriteJSON(n.Data("settings.json"), f); err != nil {
		t.Fatal(err)
	}
	q := testQueue(t, n)
	for _, id := range []string{"outside-first", "outside-second"} {
		if err := put(q, h, id); err != nil {
			t.Fatal(err)
		}
	}
	code := cli.Commands(Commands()).Main(t.Context(), []string{"admin", "hook-run", "ship"}, nil, io.Discard, io.Discard)
	s, err := q.state(h.ID)
	if code != 0 || err != nil || len(s.Last) != 2 || len(messages) != 1 {
		t.Fatal("expected one message for two failures", code, err, len(messages))
	}
	b := <-messages
	if !json.Valid(b) || !bytes.Contains(b, []byte("ship")) || !bytes.Contains(b, []byte(s.Last[1].ID)) || !strings.Contains(string(b), "7") || bytes.Contains(b, []byte("outside")) {
		t.Fatal("notice contained outside text or omitted the run")
	}
}

func TestRunnerLocks(t *testing.T) {
	t.Parallel()
	n := &node.Node{Home: t.TempDir()}
	q := testQueue(t, n)
	lock, err := lockFile(q.lockPath("one"))
	if err != nil {
		t.Fatal(err)
	}
	defer node.Unlock(lock)
	for range 4 {
		slot, err := q.slot()
		if err != nil {
			t.Fatal(err)
		}
		defer node.Unlock(slot)
	}
	// The daemon restarted. Its predecessor's children still own the locks.
	fresh := testQueue(t, n)
	if extra, err := fresh.slot(); err == nil {
		node.Unlock(extra)
		t.Fatal("accepted a fifth runner")
	}
	if other, err := lockFile(fresh.lockPath("one")); err == nil {
		node.Unlock(other)
		t.Fatal("accepted another runner for the same hook")
	}
}

// hooksOn saves hooks with one command each for the machine n.
func hooksOn(t *testing.T, n *node.Node, commands map[string]string) map[string]settings.Hook {
	t.Helper()
	t.Setenv("LYNK_HOME", n.Home)
	f, hooks := n.Settings(), map[string]settings.Hook{}
	for name, command := range commands {
		h := settings.Hook{Name: name, ID: randomID(), On: n.Name, Verify: "standard", Command: command, OnFail: "nothing"}
		f.Data["hooks/"+name+".yaml"], f.Data["hooks/"+name+".md"], hooks[name] = settings.Encode(h), hookReadme, h
	}
	if err := node.WriteJSON(n.Data("settings.json"), f); err != nil {
		t.Fatal(err)
	}
	return hooks
}

// A signal to the runner lets the command finish and leaves the rest waiting.
func TestRunnerEnds(t *testing.T) {
	n := testnet.New(t, "one").Node["one"]
	h := hooksOn(t, n, map[string]string{"ship": "touch started; while [ ! -e go ]; do sleep 0.02; done"})["ship"]
	q := testQueue(t, n)
	for _, id := range []string{"a", "b", "c"} {
		if err := put(q, h, id); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	code := make(chan int, 1)
	go func() {
		code <- cli.Commands(Commands()).Main(ctx, []string{"admin", "hook-run", "ship"}, nil, io.Discard, io.Discard)
	}()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(n.Home, "started")); err == nil {
			break
		} else if time.Now().After(end) {
			t.Fatal("did not start")
		}
	}
	cancel()
	if err := os.WriteFile(filepath.Join(n.Home, "go"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got := <-code; got != 130 {
		t.Fatal("exit", got)
	}
	if s, err := q.state(h.ID); err != nil || s.Waiting != 2 || len(s.Last) != 1 || s.Last[0].Exit != 0 {
		t.Fatal("a signal cost deliveries", err, s)
	}
}

// Four busy hooks leave room for a fifth one, also when its last runner was killed.
func TestBusyHooksTakeTurns(t *testing.T) {
	w := testnet.New(t, "one")
	n := w.Node["one"]
	t.Setenv("LYNK_PROGRAM", testnet.Program(t))
	hooks := hooksOn(t, n, map[string]string{"a": "sleep 0.1", "b": "sleep 0.1", "c": "sleep 0.1", "d": "sleep 0.1", "e": "true"})
	q := testQueue(t, n)
	for name, h := range hooks {
		for i := range 4 {
			if err := put(q, h, name+string(rune('0'+i))); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, _, err := q.claim(hooks["e"].ID); err != nil {
		t.Fatal(err)
	}
	w.Start("one", Start)
	ran := map[string]State{}
	w.Wait("all runs", func() bool {
		for name, h := range hooks {
			s, err := q.state(h.ID)
			if err != nil || len(s.Last) != 4 {
				return false
			}
			ran[name] = s
		}
		return true
	})
	first := ran["e"].Last[3].Start
	for _, name := range []string{"a", "b", "c", "d"} {
		if !first.Before(ran[name].Last[0].Start) {
			t.Fatal("the fifth hook waited until", name, "had nothing left")
		}
	}
}
