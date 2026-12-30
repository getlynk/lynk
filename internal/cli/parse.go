package cli

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/getlynk/lynk/internal/node"
)

// parse finds the command and reads its arguments. Asking for help comes back as helpText.
func (t Commands) parse(line, rest []string, tail bool) (*Ctx, *Command, string, error) {
	asks := slices.DeleteFunc(slices.Clone(line), func(s string) bool { return s == "-h" || s == "--help" || s == "help" || s == "--json" })
	if len(asks) == 1 && asks[0] == "--version" {
		return nil, nil, "", helpText("lynk " + node.Version)
	}
	if len(asks) == 0 {
		return nil, nil, "", helpText(t.overview())
	}
	noun := asks[0]
	if t.of(noun) == nil {
		return nil, nil, "", t.noNoun(noun, asks[1:])
	}
	if len(asks) == 1 {
		return nil, nil, "", helpText(t.about(noun))
	}
	cmd := t.Find(noun, asks[1])
	if cmd == nil {
		return nil, nil, "", t.noVerb(noun, asks[1], len(asks) > 2 && !strings.HasPrefix(asks[2], "-"))
	}
	words := line[slices.Index(line, asks[1])+1:]
	if slices.Contains(words, "--help") || slices.Contains(words, "-h") {
		return nil, nil, "", helpText(cmd.help())
	}
	values, on, err := cmd.read(words)
	if err == nil {
		if tail && cmd.Tail == "" {
			err = errors.New("it takes nothing after --")
		} else if !tail && cmd.Tail != "" && !cmd.OptionalTail {
			err = usage("missing", "it needs -- %s at the end", cmd.Tail)
		}
	}
	if err == nil && tail && len(rest) == 0 {
		err = usage("missing", "it needs a %s after --", cmd.Tail)
	}
	if err != nil {
		var p *Problem
		if !errors.As(err, &p) {
			p = &Problem{Code: "bad_value"}
		}
		p.Text = fmt.Sprintf("%s\n  %s", err, cmd.usage())
		p.Err = Wrong{p.Text}
		if p.Code != "unknown_command" || len(p.Next) == 0 {
			p.Next = []Next{{Command: "lynk " + noun + " " + cmd.Verb + " --help"}}
		}
		return nil, nil, "", p
	}
	n, err := node.Open()
	if err != nil && !(cmd.Early && errors.Is(err, node.ErrNotSetUp)) {
		return nil, nil, "", err
	}
	dir, err := os.Getwd()
	if err != nil {
		return nil, nil, "", fmt.Errorf("the folder you are in is gone: %w", err)
	}
	return &Ctx{Node: n, Dir: node.Real(dir), Rest: rest, values: values, details: map[string]any{}}, cmd, on, nil
}

// read sorts the words after the verb into its arguments. Options may stand anywhere.
func (c *Command) read(line []string) (map[string][]string, string, error) {
	values, given := map[string][]string{}, []string(nil)
	args := c.Args
	if c.On {
		args = append(slices.Clone(args), onOption)
	}
	for i := 0; i < len(line); i++ {
		word := line[i]
		if word == "--json" {
			continue
		}
		if word == "-" || !strings.HasPrefix(word, "-") {
			given = append(given, word)
			continue
		}
		name, value, has := strings.Cut(word, "=")
		at := slices.IndexFunc(args, func(a Arg) bool { return a.option() && (a.Name == name || a.Short == name) })
		if at < 0 {
			if dest := movedOption[c.Noun+" "+c.Verb+" "+name]; dest != "" {
				return nil, "", &Problem{Code: "unknown_command", Text: fmt.Sprintf("%s moved to %s.", name, dest), Next: []Next{{Command: dest}}}
			}
			var known []string
			for _, a := range args {
				if a.option() {
					known = append(known, a.Name)
				}
			}
			if near := closest(name, known, 3); near != "" {
				return nil, "", usage("unknown_option", "it does not know %s. Did you mean %s?", name, near)
			}
			return nil, "", usage("unknown_option", "it does not know %s", name)
		}
		a := args[at]
		if a.Is == Switch {
			if has {
				return nil, "", fmt.Errorf("%s takes no value", a.Name)
			}
			values[a.Name] = []string{"yes"}
			continue
		}
		if !has {
			if i++; i >= len(line) || line[i] == "--json" {
				return nil, "", usage("missing", "%s needs a value: %s", a.Name, a.meta())
			}
			value = line[i]
		}
		if len(values[a.Name]) > 0 && !a.Many {
			return nil, "", fmt.Errorf("%s stands there twice", a.Name)
		}
		values[a.Name] = append(values[a.Name], value)
	}
	for i, a := range args {
		if a.option() {
			if a.Required && len(values[a.Name]) == 0 {
				return nil, "", usage("missing", "it needs %s %s", a.Name, a.meta())
			}
		} else {
			take := min(1, len(given))
			if a.Many { // leave enough for the words that follow
				after := 0
				for _, b := range args[i+1:] {
					if !b.option() && !b.Optional {
						after++
					}
				}
				take = max(0, len(given)-after)
			}
			if take == 0 && !a.Optional {
				return nil, "", usage("missing", "it needs %s", a.meta())
			}
			if take > 0 {
				values[a.Name], given = given[:take], given[take:]
			}
		}
		if len(values[a.Name]) == 0 && a.Default != "" {
			values[a.Name] = []string{a.Default}
		}
		for _, v := range values[a.Name] {
			if _, err := strconv.Atoi(v); a.Is == Number && err != nil {
				return nil, "", fmt.Errorf("%s must be a number, not %q", a.label(), v)
			}
			if len(a.OneOf) > 0 && !slices.Contains(a.OneOf, v) {
				return nil, "", fmt.Errorf("%s must be one of %s, not %q", a.label(), strings.Join(a.OneOf, ", "), v)
			}
		}
	}
	if len(given) > 0 {
		return nil, "", fmt.Errorf("it does not know what to do with %q", given[0])
	}
	on := ""
	if c.On && len(values["--on"]) > 0 {
		on = values["--on"][0]
	}
	return values, on, nil
}

func usage(code, format string, args ...any) error {
	return &Problem{Code: code, Text: fmt.Sprintf(format, args...)}
}

var onOption = Option("--on", "MACHINE", "on this machine instead of here")

func (a Arg) meta() string {
	switch {
	case a.Meta != "":
		return a.Meta
	case len(a.OneOf) > 0:
		return strings.Join(a.OneOf, "|")
	}
	return strings.ToUpper(strings.TrimLeft(a.Name, "-"))
}

func (a Arg) label() string {
	if a.option() {
		return a.Name
	}
	return a.meta()
}
