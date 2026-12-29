package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

func TestHookCommands(t *testing.T) {
	if testing.Short() {
		t.Skip("two daemons, detached runners and the sealed vault")
	}
	w := testnet.New(t, "one", "two")
	key, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range w.Node {
		id := n.Identity
		id.Vault = key.String()
		if err := n.Become(id); err != nil {
			t.Fatal(err)
		}
	}
	start := func(d *node.Daemon) { project.Start(d); Start(d) }
	one := w.Start("one", start)
	two := w.Start("two", start)
	prior := place
	t.Cleanup(func() { place = prior })
	place = func(_ context.Context, _ *node.Node, need machine.Need) (machine.Choice, error) {
		if need.Group != "crons" {
			t.Error("wrong placement group")
		}
		return machine.Choice{Machine: need.Only}, nil
	}
	t.Setenv("LYNK_HOME", one.Home)
	t.Chdir(one.Home)
	call := func(want int, in string, args ...string) string {
		t.Helper()
		var out, log bytes.Buffer
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		code := cli.Commands(Commands()).Main(ctx, append([]string{"hook"}, args...), strings.NewReader(in), &out, &log)
		if code != want {
			t.Fatalf("hook %s exited %d, want %d", args[0], code, want)
		}
		return out.String()
	}
	secret := func(h settings.Hook) Secret {
		t.Helper()
		b, err := project.Secret(t.Context(), one.Node, "hook/"+h.ID)
		var s Secret
		if err != nil || json.Unmarshal(b, &s) != nil || s.Current == "" {
			t.Fatal("expected sealed secret")
		}
		return s
	}
	add := []string{"add", "ship", "--verify", "url", "--on", "two", "--on-fail", "nothing", "--readme", "-", "--only", "ref=main", "--", "printf '%s:' \"$HOOK_X_EVENT\"; cat"}
	printed := call(0, hookReadme, add...)
	h, err := one.Settings().Hook("ship")
	if err != nil {
		t.Fatal(err)
	}
	first := secret(h)
	if strings.Count(printed, first.Current) != 1 {
		t.Fatal("expected the generated URL once")
	}
	// JSON hides the new secret, so people make another one. The sender still has the first.
	call(0, "", "set", "ship", "--new-secret", "--json")
	printed = call(0, "", "set", "ship", "--new-secret")
	next := secret(h)
	if !strings.Contains(printed, next.Current) || len(next.Old) != 2 || next.Old[1].Key != first.Current || time.Until(next.Old[1].Until) < 23*time.Hour {
		t.Fatal("rotation did not preserve the earlier secrets")
	}
	for _, args := range [][]string{{"show", "ship"}, {"show", "ship", "--json"}, {"list", "--json"}} {
		result := call(0, "", args...)
		if !strings.Contains(result, "[secret]") || strings.Contains(result, first.Current) || strings.Contains(result, next.Current) {
			t.Fatal("secret was exposed")
		}
	}
	if got := call(0, "raw data", "run", "ship", "--data", "-", "--header", "X-Event: push"); got != "push:raw data" {
		t.Fatal("remote output or stdin was wrong")
	}
	q := testQueue(t, two.Node)
	state, err := q.state(h.ID)
	if err != nil || len(state.Last) != 1 {
		t.Fatal("missing run", err)
	}
	r := state.Last[0]
	if got := call(0, "", "logs", "ship", "--id", r.ID); got != "push:raw data" {
		t.Fatal("log differs")
	}
	if got := call(0, "", "show", "ship", "--id", r.ID); !strings.Contains(got, "x-event: push") || !strings.HasSuffix(got, "raw data") {
		t.Fatal("body or header differs")
	}
	if got := call(0, "", "run", "ship", "--id", r.ID); got != "push:raw data" {
		t.Fatal("could not replay")
	}
	// The gateway only has the delivery token, and cannot call a hook
	// on another machine, another way in, or as an internal caller.
	external := Delivery{Hook: h.ID, ID: "event", Body: []byte(`{"ref":"main"}`)}
	for _, via := range []string{Domain, Funnel, "work", "run"} {
		external.Via = via
		if sendDelivery(t.Context(), two.Me().Address, Token(two.Key), external) {
			t.Fatal("accepted wrong way in", via)
		}
	}
	external.Via = Private
	if sendDelivery(t.Context(), two.Me().Address, two.Key, external) || sendDelivery(t.Context(), one.Me().Address, Token(one.Key), external) {
		t.Fatal("accepted wrong token or machine")
	}
	for range 2 {
		if !sendDelivery(t.Context(), two.Me().Address, Token(two.Key), external) {
			t.Fatal("private delivery was refused")
		}
	}
	call(0, "", "stop", "ship")
	msg := Delivery{Hook: h.ID, ID: "receipt", Via: "work", Body: []byte(`{"ref":"main"}`)}
	if err := Deliver(t.Context(), one.Node, h, msg); !errors.Is(err, ErrLater) {
		t.Fatal("accepted while paused")
	}
	call(0, "", "start", "ship")
	if err := Deliver(t.Context(), one.Node, h, Delivery{ID: "ignored", Via: "work", Body: []byte(`{"ref":"other"}`)}); err != nil {
		t.Fatal(err)
	}
	if err := Deliver(t.Context(), one.Node, h, msg); err != nil {
		t.Fatal(err)
	}
	call(0, "", "move", "ship", "one")
	h, err = one.Settings().Hook("ship")
	if err != nil || h.On != "one" {
		t.Fatal("move failed")
	}
	dest := testQueue(t, one.Node)
	if err := Deliver(t.Context(), one.Node, h, msg); err != nil {
		t.Fatal(err)
	}
	if state, err = dest.state(h.ID); err != nil || len(state.Last) != 0 || state.Waiting != 0 || state.Running != nil {
		t.Fatal("receipt did not move")
	}
	if state, err = q.state(h.ID); err != nil || len(state.Last) != 4 {
		t.Fatal("source did not drain or lost its history")
	}
	call(0, "", "rm", "ship")
	if _, err := project.Secret(t.Context(), one.Node, "hook/"+h.ID); !errors.Is(err, project.ErrNoSecret) {
		t.Fatal("secret remained")
	}
	printed = call(0, hookReadme, append([]string{add[0], "--json"}, add[1:]...)...)
	fresh, err := one.Settings().Hook("ship")
	if err != nil || fresh.ID == h.ID {
		t.Fatal("reused an id")
	}
	if !json.Valid([]byte(printed)) || strings.Contains(printed, secret(fresh).Current) {
		t.Fatal("secret in JSON")
	}
	if err := Deliver(t.Context(), one.Node, fresh, msg); !errors.Is(err, ErrLater) {
		t.Fatal("old delivery reached new hook")
	}
	if s, err := q.state(fresh.ID); err != nil || s.Waiting != 0 || s.Running != nil || len(s.Last) != 0 {
		t.Fatal("new hook inherited old history")
	}
	call(1, "", "move", "ship", "one", "--gone")
	w.Stop("two")
	call(0, "", "move", "ship", "one", "--gone")
	call(0, "", "set", "ship", "--command", "exit 17")
	call(17, "", "run", "ship", "--json")

	// Stop keeps what waits, start runs it, a removal drops it.
	call(0, "", "set", "ship", "--command", "while [ ! -e go ]; do sleep 0.05; done")
	gate := filepath.Join(one.Home, "go")
	hold := func(ids ...string) {
		t.Helper()
		for _, id := range ids {
			if err := Deliver(t.Context(), one.Node, settings.Hook{ID: fresh.ID, On: "one"}, Delivery{ID: id, Body: msg.Body}); err != nil {
				t.Fatal(err)
			}
		}
		at := func(what string, ok func(State) bool) {
			w.Wait(what, func() bool { s, err := dest.state(fresh.ID); return err == nil && ok(s) })
		}
		at("a run and one that waits", func(s State) bool { return s.Running != nil && s.Waiting == 1 })
		call(0, "", "stop", "ship")
		call(1, "", "run", "ship")
		if err := os.WriteFile(gate, nil, 0600); err != nil {
			t.Fatal(err)
		}
		at("the end of the run", func(s State) bool { return s.Running == nil })
		if s, err := dest.state(fresh.ID); err != nil || s.Waiting != 1 {
			t.Fatal("a stopped hook went on", err)
		}
	}
	hold("a", "b")
	call(0, "", "start", "ship")
	w.Wait("what waited", func() bool { s, err := dest.state(fresh.ID); return err == nil && s.Waiting == 0 && s.Running == nil })
	if err := os.Remove(gate); err != nil {
		t.Fatal(err)
	}
	hold("c", "d")
	if got := call(0, "", "rm", "ship"); !strings.Contains(got, "1 waiting") {
		t.Fatal("did not say what was not run", got)
	}
	if s, err := dest.state(fresh.ID); err != nil || s.Waiting != 0 || s.Last[0].Why != dropped || s.Last[0].Exit != 1 {
		t.Fatal("dropped delivery is not in the history", err, s)
	}
	var bodies int
	if err := dest.QueryRow("SELECT count(*) FROM runs WHERE hook=? AND (body IS NOT NULL OR length(header)>2)", fresh.ID).Scan(&bodies); err != nil || bodies != 0 {
		t.Fatal("what arrived outlives its hook", err, bodies)
	}
}
