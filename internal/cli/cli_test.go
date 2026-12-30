package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

var got *Ctx

func table(run func(*Ctx) error) Commands {
	keep := func(c *Ctx) error { got = c; return run(c) }
	return Commands{
		{Noun: "machine", Verb: "set", Args: []Arg{Name}, Run: keep},
		{Noun: "cron", Verb: "add", Summary: "add one", Tail: "COMMAND", Run: keep, Args: []Arg{Name,
			Option("--when", "TIME", "when").Must(), Option("--timeout", "TIME", "stop it").Or("1h"), Option("--on", "MACHINE", "where")}},
		{Noun: "cron", Verb: "show", Summary: "one of them", On: true, Run: keep, Args: []Arg{Name}},
		{Noun: "cron", Verb: "list", Summary: "all", Run: keep},
		{Noun: "site", Verb: "publish", Summary: "publish", Tail: "COMMAND", OptionalTail: true, Run: keep, Args: []Arg{Name, Word("source", "PORT", "")}},
		{Noun: "env", Verb: "share", Summary: "share", Run: keep, Args: []Arg{Word("names", "KEY", "").Several(), Word("to", "PLACE", ""),
			Count("--days", "how long"), Yes("--force", "yes"), Option("--from", "X", "from").Several()}},
	}
}

func try(t *testing.T, run func(*Ctx) error, line ...string) (int, string, string) {
	t.Helper()
	n := &node.Node{Home: t.TempDir()}
	t.Setenv("LYNK_HOME", n.Home)
	if err := n.Become(node.Identity{Name: "one", Key: "k"}); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	code := table(run).Main(t.Context(), line, strings.NewReader(""), &out, &errs)
	return code, out.String(), errs.String()
}

func fine(*Ctx) error { return nil }

func TestArguments(t *testing.T) {
	if code, _, e := try(t, fine, "cron", "add", "--when", "0 3 * * *", "x", "--", "sh", "-c", "--json"); code != 0 {
		t.Fatal(code, e)
	}
	if got.Text("name") != "x" || got.Text("--when") != "0 3 * * *" || got.Text("--timeout") != "1h" || strings.Join(got.Rest, " ") != "sh -c --json" || got.JSON {
		t.Fatal(got)
	}
	if code, _, e := try(t, fine, "env", "share", "A", "--from=1", "B", "--days", "3", "C", "--from", "2", "--force"); code != 0 {
		t.Fatal(code, e)
	}
	if len(got.All("names")) != 2 || got.Text("to") != "C" || got.Int("--days") != 3 || len(got.All("--from")) != 2 || !got.Has("--force") {
		t.Fatal(got)
	}
	if code, _, e := try(t, fine, "site", "publish", "demo", "3000"); code != 0 || len(got.Rest) != 0 {
		t.Fatal(code, e, got)
	}
	if code, _, e := try(t, fine, "site", "publish", "demo", "3000", "--", "pnpm", "dev"); code != 0 || strings.Join(got.Rest, " ") != "pnpm dev" {
		t.Fatal(code, e, got)
	}
	if code, _, e := try(t, fine, "site", "publish", "demo", "3000", "--"); code != 2 || !strings.Contains(e, "it needs a COMMAND after --") {
		t.Fatal(code, e)
	}
	if code, out, _ := try(t, fine, "site", "publish", "--help"); code != 0 || !strings.Contains(out, "[-- COMMAND]") {
		t.Fatal(code, out)
	}
	for said, line := range map[string]string{
		"it needs NAME":                       "cron add --when x -- y",
		"it needs --when TIME":                "cron add x -- y",
		"it needs -- COMMAND at the end":      "cron add x --when y",
		"it needs a COMMAND after --":         "cron add x --when y --",
		"it takes nothing after --":           "cron show x -- y",
		"Did you mean --when":                 "cron add x --wehn y -- z",
		"must be a number":                    "env share a b --days x",
		"--when needs a value":                "cron add x --when",
		`do not know what to do with "extra"`: "",
		"Did you mean: lynk cron show NAME":   "cron status x",
		"Did you mean: lynk cron list":        "jobs ls",
		"Did you mean: lynk cron add":         "schedule create",
		"cron has no `frobnicate`":            "cron frobnicate",
		"there is no `lynk frobnicate`":       "frobnicate",
	} {
		if line == "" {
			continue
		}
		if code, _, e := try(t, fine, strings.Fields(line)...); code != 2 || !strings.Contains(e, said) {
			t.Errorf("%s: %d %s", line, code, e)
		}
	}
}

func TestAnswers(t *testing.T) {
	code, out, _ := try(t, func(c *Ctx) error { c.Say("one\ntwo"); c.Set("n", 3); c.Attention(); return nil }, "cron", "list", "--json")
	var v struct {
		OK      bool
		Exit, N int
		Text    []string
	}
	if json.Unmarshal([]byte(out), &v) != nil || code != 3 || v.OK || v.Exit != 3 || v.N != 3 || len(v.Text) != 2 {
		t.Fatal(code, out)
	}
	code, out, _ = try(t, func(c *Ctx) error { return errors.New("no <luck>") }, "cron", "list", "--json")
	if code != 1 || !strings.Contains(out, `"error": "no <luck>"`) {
		t.Fatal(code, out)
	}
	if code, _, _ = try(t, func(c *Ctx) error { return Exit(7) }, "cron", "list"); code != 7 {
		t.Fatal(code)
	}
	for _, line := range []string{"", "cron", "cron add --help", "help cron", "cron help", "--version"} {
		if code, out, _ := try(t, fine, strings.Fields(line)...); code != 0 || out == "" {
			t.Fatal(line, code, out)
		}
	}
}

func TestProblems(t *testing.T) {
	for _, tc := range []struct{ line, code, next string }{
		{"cron status batch", "unknown_command", "lynk cron show --help"},
		{"jobs ls", "unknown_command", "lynk cron list"},
		{"machine clean", "unknown_command", "lynk disk clean --dry-run"},
		{"machine set one --keep item", "unknown_command", "lynk disk set NAME --keep ITEM"},
		{"machine set one --keep=item", "unknown_command", "lynk disk set NAME --keep ITEM"},
		{"machine set one --all-images yes", "unknown_command", "lynk disk set NAME --all-images yes|no"},
		{"machine set one --all-images=no", "unknown_command", "lynk disk set NAME --all-images yes|no"},
		{"cron add --wehn", "unknown_option", "lynk cron add --help"},
		{"cron show", "missing", "lynk cron show --help"},
		{"cron add x --when", "missing", "lynk cron add --help"},
		{"env share a b --days x", "bad_value", "lynk env share --help"},
	} {
		exit, out, _ := try(t, fine, append(strings.Fields(tc.line), "--json")...)
		var v Problem
		if json.Unmarshal([]byte(out), &v) != nil || exit != 2 || v.Code != tc.code || len(v.Next) != 1 || v.Next[0].Command != tc.next {
			t.Errorf("%s: %d %s", tc.line, exit, out)
		}
	}
	for _, tc := range []struct {
		err   error
		code  string
		later bool
	}{
		{node.ErrAway, "machine_away", true}, {node.ErrPaused, "hub_paused", true}, {&settings.Conflict{Paths: []string{"network.yaml"}}, "settings_conflict", false}, {&node.Failed{Status: 429}, "daily_limit", true},
	} {
		exit, out, _ := try(t, func(c *Ctx) error { return fmt.Errorf("wrapped: %w", tc.err) }, "cron", "list", "--json")
		var v Problem
		if json.Unmarshal([]byte(out), &v) != nil || exit != 1 || v.Code != tc.code || v.Later != tc.later {
			t.Errorf("%s: %d %s", tc.code, exit, out)
		}
	}
	const cmd = "lynk work retry batch"
	for _, msg := range []string{"check first", "check first before " + cmd} {
		_, _, log := try(t, func(c *Ctx) error { return Fix("work_problem", msg, cmd, true) }, "cron", "list")
		if strings.Count(log, cmd) != 1 || !strings.Contains(log, "Ask first") {
			t.Fatal(log)
		}
	}
	for _, want := range []int{0, 3} {
		exit, out, _ := try(t, func(c *Ctx) error {
			c.Next(cmd, "may start a second agent", true)
			if want == 3 {
				c.Attention()
			}
			return nil
		}, "cron", "list", "--json")
		var v struct{ Next []Next }
		if json.Unmarshal([]byte(out), &v) != nil || exit != want || len(v.Next) != 1 || !v.Next[0].Ask || v.Next[0].Command != cmd {
			t.Fatal(exit, out)
		}
	}
}
