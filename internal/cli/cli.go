// Package cli is the command `lynk NOUN VERB [NAME] [options]`, without exceptions. Modules bring rows for one table. The
// help, the errors, the tools for agents and the check of the skills are made from that table.
//
// A verb means the same everywhere: add or publish makes, list and show look, start and stop can be undone, rm can't for long.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/getlynk/lynk/internal/node"
)

// Command is one row of the table.
type Command struct {
	Noun, Verb   string
	Summary      string // one line, starting small, without a full stop
	Args         []Arg
	Tail         string // what follows a literal --, such as COMMAND; it is passed on untouched
	OptionalTail bool   // -- TAIL may be omitted
	On           bool   // --on MACHINE runs all of it there. A command that places something brings an option --on of its own
	Early        bool   // also before this machine is set up
	Hidden       bool   // only LYNK itself calls it
	Run          func(*Ctx) error
}

// Arg is a word or an option of a command.
type Arg struct {
	Name     string // "name" for a word, "--days" for an option
	Short    string // "-o"
	Meta     string // how the help calls the value
	Help     string
	Is       Kind
	Required bool // an option that must be there. Words must, unless Optional
	Optional bool
	Many     bool // words: one or more; options: may be repeated
	Default  string
	OneOf    []string
}

type Kind int

const (
	Text Kind = iota
	Number
	Switch // an option without a value
)

// The usual ones. A module changes a copy: cli.Name.Maybe().
var Name = Word("name", "NAME", "")

func Word(name, meta, help string) Arg   { return Arg{Name: name, Meta: meta, Help: help} }
func Option(name, meta, help string) Arg { return Arg{Name: name, Meta: meta, Help: help} }
func Count(name, help string) Arg        { return Arg{Name: name, Meta: "N", Help: help, Is: Number} }
func Yes(name, help string) Arg          { return Arg{Name: name, Help: help, Is: Switch} }
func (a Arg) Maybe() Arg                 { a.Optional = true; return a }
func (a Arg) Must() Arg                  { a.Required = true; return a }
func (a Arg) Several() Arg               { a.Many = true; return a }
func (a Arg) Or(value string) Arg        { a.Default = value; return a }
func (a Arg) Among(values ...string) Arg { a.OneOf = values; return a }

func (a Arg) option() bool { return strings.HasPrefix(a.Name, "-") }

// Ctx is what a command works with. It ends when the person presses Ctrl-C.
type Ctx struct {
	context.Context
	Node *node.Node
	In   io.Reader
	Out  io.Writer // text for the reader; with --json it is kept for "text"
	Log  io.Writer // progress and remarks, never part of the answer
	Dir  string    // where it was called
	By   string    // who asked, for the history
	Rest []string  // what followed --
	JSON bool

	values    map[string][]string
	details   map[string]any
	attention bool
}

func (c *Ctx) Text(name string) string {
	if v := c.values[name]; len(v) > 0 {
		return v[0]
	}
	return ""
}
func (c *Ctx) All(name string) []string { return c.values[name] }
func (c *Ctx) Has(name string) bool     { return len(c.values[name]) > 0 }
func (c *Ctx) Int(name string) int      { n, _ := strconv.Atoi(c.Text(name)); return n }

func (c *Ctx) Say(format string, a ...any)  { fmt.Fprintf(c.Out, format+"\n", a...) }
func (c *Ctx) Note(format string, a ...any) { fmt.Fprintf(c.Log, format+"\n", a...) }

// Set puts something into the JSON answer.
func (c *Ctx) Set(name string, v any) { c.details[name] = v }

// Attention makes the exit code 3: it ran, and something needs attention.
func (c *Ctx) Attention() { c.attention = true }

func (c *Ctx) Table(rows [][]string) { fmt.Fprintln(c.Out, Table(rows, "", 0)) }

// Raw writes past the JSON answer, for a command that prints a file.
func (c *Ctx) Raw() io.Writer { c.JSON = false; return os.Stdout }

// Wrong is a use that does not exist. Exit code 2.
type Wrong struct{ Text string }

func (w Wrong) Error() string { return w.Text }

// Exit ends with a code and says nothing more.
type Exit int

func (e Exit) Error() string { return fmt.Sprintf("exit %d", int(e)) }

// Detailed is an error that has more to tell in JSON.
type Detailed interface{ Details() map[string]any }

// Problem and Next also travel in peer responses.
type Problem = node.Problem
type Next = node.Next

// Next gives a program or person a follow-up for a completed command.
func (c *Ctx) Next(command, why string, ask bool) {
	step := Next{Command: command, Why: why, Ask: ask}
	if c.JSON {
		steps, _ := c.details["next"].([]Next)
		c.Set("next", append(steps, step))
	} else {
		showNext(c.Out, "", step)
	}
}

func showNext(w io.Writer, text string, n Next) {
	if n.Ask && text == "" {
		n.Why = strings.TrimSpace("Ask first. " + n.Why)
	} else if n.Ask {
		fmt.Fprintln(w, "  Ask first. This can destroy or take over something.")
	}
	if !strings.Contains(text, n.Command) {
		if text != "" && n.Why != "" {
			fmt.Fprintln(w, "  "+n.Why)
		}
		if text == "" && n.Why != "" {
			fmt.Fprintf(w, "  %s  %s\n", n.Command, n.Why)
		} else {
			fmt.Fprintln(w, "  "+n.Command)
		}
	}
}

// Fix names the next command without putting it into the prose.
func Fix(code, text, command string, ask bool) *Problem {
	return node.Fix(code, text, command, ask)
}

// Main runs one command and returns the exit code.
func (t Commands) Main(ctx context.Context, argv []string, in io.Reader, out, errs io.Writer) int {
	line, rest, tail := argv, []string(nil), false
	if i := slices.Index(argv, "--"); i >= 0 {
		line, rest, tail = argv[:i], argv[i+1:], true
	}
	asJSON := slices.Contains(line, "--json")
	c, cmd, on, err := t.parse(line, rest, tail)
	var help helpText
	if errors.As(err, &help) {
		fmt.Fprintln(out, string(help))
		return 0
	}
	if err != nil {
		var wrong Wrong
		if errors.As(err, &wrong) {
			return fail(asJSON, 2, err, out, errs)
		}
		return fail(asJSON, 1, err, out, errs)
	}
	c.Context, c.In, c.Out, c.Log, c.JSON = ctx, in, out, errs, asJSON
	if c.By = os.Getenv("LYNK_BY"); c.By == "" {
		c.By = c.Node.Name
	}
	if on != "" && on != c.Node.Name {
		code, err := c.there(on, argv)
		if err != nil {
			return fail(asJSON, 1, err, out, errs)
		}
		return code
	}
	var text strings.Builder
	if asJSON {
		c.Out = &text
	}
	err = cmd.Run(c)
	var exit Exit
	if errors.As(err, &exit) {
		if !c.JSON || int(exit) == 0 {
			return int(exit)
		}
	} else if ctx.Err() != nil {
		return 130
	} else if err != nil {
		var wrong Wrong
		if errors.As(err, &wrong) {
			return fail(c.JSON, 2, err, out, errs)
		}
		return fail(c.JSON, 1, err, out, errs)
	}
	code := int(exit)
	if code == 0 && c.attention {
		code = 3
	}
	if c.JSON {
		answer := map[string]any{"ok": code == 0, "exit": code, "text": lines(text.String())}
		for k, v := range c.details {
			answer[k] = v
		}
		writeJSON(out, answer)
	}
	return code
}

// there runs the same line on another machine, in the same folder under the home folder.
func (c *Ctx) there(machine string, argv []string) (int, error) {
	call := node.Call{By: c.By}
	for i := 0; i < len(argv); i++ {
		switch {
		case argv[i] == "--":
			call.Argv = append(call.Argv, argv[i:]...)
			i = len(argv)
		case argv[i] == "--on":
			i++
		case strings.HasPrefix(argv[i], "--on="):
		default:
			call.Argv = append(call.Argv, argv[i])
		}
	}
	dir, ok := c.Node.FromHome(c.Dir)
	if !ok {
		c.Note("%s is not in your home folder, so it runs in the home folder of %s", c.Dir, machine)
	}
	call.Dir = dir
	return c.Node.Run(c, machine, call, c.In, c.Out, c.Log)
}

func fail(asJSON bool, code int, err error, out, errs io.Writer) int {
	p := node.Explain(err)
	if code == 2 && p == nil {
		p = &Problem{Code: "bad_value"}
	}
	if !asJSON {
		fmt.Fprintf(errs, "lynk: %s\n", err)
		if p != nil {
			for _, step := range p.Next {
				showNext(errs, err.Error(), step)
			}
		}
		return code
	}
	answer := map[string]any{}
	var more Detailed
	if p != nil {
		answer = p.Details()
	} else if errors.As(err, &more) {
		answer = more.Details()
	}
	answer["ok"], answer["exit"], answer["error"] = false, code, err.Error()
	writeJSON(out, answer)
	return code
}

func writeJSON(w io.Writer, v any) {
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	e.SetIndent("", " ")
	_ = e.Encode(v)
}

func lines(s string) []string {
	if s = strings.TrimRight(s, "\n"); s == "" {
		return []string{}
	}
	return strings.Split(s, "\n")
}

// Remote forwards a command whose owner was found here. Like --on it passes
// the complete answer back, including a failure or a request for attention.
func (c *Ctx) Remote(machine string, args ...string) error {
	var answer strings.Builder
	out := c.Out
	if c.JSON {
		args = append(args, "--json")
		out = &answer
	}
	code, err := c.Node.Run(c, machine, node.Call{By: c.By, Argv: args}, nil, out, c.Log)
	if err != nil {
		return err
	}
	if !c.JSON {
		return Exit(code)
	}
	if json.Unmarshal([]byte(answer.String()), &c.details) != nil {
		return errors.New("could not read the response from " + machine)
	}
	if code != 0 {
		return Exit(code)
	}
	return nil
}

// Gone only applies to move and rm. Never replay other arguments, which can
// include credentials, and never suggest taking over from a reachable host.
func (c *Ctx) Gone(noun string, err error) error {
	if err != nil {
		if p := node.Explain(err); p != nil && p.Code == "hub_away" {
			return err
		}
	}
	verb, dest := "rm", ""
	if c.Has("machine") {
		verb, dest = "move", " "+c.Text("machine")
	}
	cmd := "lynk " + noun + " " + verb + " " + c.Text("name") + dest
	if c.Has("--gone") {
		return Fix("machine_online", "the old machine still answers. Repeat without --gone", cmd, true)
	}
	return &Problem{Code: "machine_away", Text: err.Error() + ". Wait, or continue only if the old machine is gone for good", Later: true, Err: err, Next: []Next{{Command: cmd + " --gone", Ask: true}}}
}
