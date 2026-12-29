package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/node"
)

var got *Ctx

func table(run func(*Ctx) error) Commands {
	keep := func(c *Ctx) error { got = c; return run(c) }
	return Commands{
		{Noun: "cron", Verb: "add", Summary: "add one", Tail: "COMMAND", Run: keep, Args: []Arg{Name,
			Option("--when", "TIME", "when").Must(), Option("--timeout", "TIME", "stop it").Or("1h"), Option("--on", "MACHINE", "where")}},
		{Noun: "cron", Verb: "show", Summary: "one of them", On: true, Run: keep, Args: []Arg{Name}},
		{Noun: "cron", Verb: "list", Summary: "all", Run: keep},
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
