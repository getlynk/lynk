package cli

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// Commands is the whole table.
type Commands []Command

// Nouns in the order people read them.
var Nouns = [][2]string{
	{"project", "your repositories, the same on every machine"},
	{"env", "the .env keys of this project, shared between machines"},
	{"db", "a database for each worktree, copied from production"},
	{"server", "dev servers, services, containers and simulators that run"},
	{"simulator", "iOS and Android simulators of your own, on the machine with the most room"},
	{"site", "web pages and apps with an address, private unless you say so"},
	{"artifact", "what you made for a person: a private link with every version"},
	{"cron", "commands that run on a schedule"},
	{"hook", "commands that run when something arrives, such as a webhook"},
	{"work", "tasks for agents, each started once"},
	{"task", "what your apps may ask an agent for, and the answers"},
	{"posthog", "questions to a PostHog project"},
	{"runner", "GitHub Actions jobs that run on these machines"},
	{"machine", "the computers, what each is for, and how busy they are"},
	{"disk", "free space, cleanup, growth and what fills each disk"},
	{"phone", "a notification on the owner's phone, from a script. T3 sends one itself when a thread ends"},
	{"admin", "running LYNK itself"},
}

type helpText string

func (h helpText) Error() string { return string(h) }

func (t Commands) Find(noun, verb string) *Command {
	for i := range t {
		if t[i].Noun == noun && t[i].Verb == verb {
			return &t[i]
		}
	}
	return nil
}

// of has the commands of a noun, nil if there is no such noun.
func (t Commands) of(noun string) []Command {
	if !slices.ContainsFunc(Nouns, func(n [2]string) bool { return n[0] == noun }) {
		return nil
	}
	out := []Command{}
	for _, c := range t {
		if c.Noun == noun && !c.Hidden {
			out = append(out, c)
		}
	}
	return out
}

func (t Commands) verbs(noun string) (out []string) {
	for _, c := range t.of(noun) {
		out = append(out, c.Verb)
	}
	return out
}

func (t Commands) overview() string {
	var rows [][]string
	for _, n := range Nouns {
		rows = append(rows, []string{n[0], n[1]})
	}
	return "LYNK links your machines and projects. Every command is: lynk NOUN VERB [NAME] [options]\n\n" + Table(rows, "  ", 44) +
		"\n\nlynk NOUN lists what it can do. Verbs mean the same everywhere: list, show, logs, add or publish, start, stop, move, rm.\n" +
		"Every command takes --help and --json. " +
		"Exit codes: 0 fine, 1 it did not work, 2 wrong usage, 3 it ran and something needs attention."
}

func (t Commands) about(noun string) string {
	rows, on, text := [][]string{}, false, ""
	for _, n := range Nouns {
		if n[0] == noun {
			text = n[1]
		}
	}
	for _, c := range t.of(noun) {
		rows = append(rows, []string{strings.TrimPrefix(c.usage(), "lynk "+noun+" "), c.Summary})
		on = on || c.On
	}
	s := fmt.Sprintf("lynk %s: %s\n\n%s\n\nOptions: lynk %s VERB --help", noun, text, Table(rows, "  ", 44), noun)
	if on {
		s += ". --on MACHINE does it there"
	}
	return s
}

// usage is what must follow a verb: lynk cron add NAME --when TIME -- COMMAND.
func (c *Command) usage() string {
	said := []string{"lynk", c.Noun, c.Verb}
	for _, a := range c.Args {
		switch {
		case a.option() && a.Required:
			said = append(said, a.Name+" "+a.meta())
		case a.option():
		case a.Optional:
			said = append(said, "["+a.meta()+"]")
		case a.Many:
			said = append(said, a.meta()+"...")
		default:
			said = append(said, a.meta())
		}
	}
	if c.Tail != "" {
		if c.OptionalTail {
			said = append(said, "[-- "+c.Tail+"]")
		} else {
			said = append(said, "-- "+c.Tail)
		}
	}
	return strings.Join(said, " ")
}

func (c *Command) help() string {
	args := c.Args
	if c.On {
		args = append(slices.Clone(args), onOption)
	}
	args = append(slices.Clone(args), Yes("--json", "print one JSON object instead of text"))
	var words, options [][]string
	for _, a := range args {
		help := a.Help
		if len(a.OneOf) > 0 && a.Meta != "" {
			help += " (" + strings.Join(a.OneOf, ", ") + ")"
		}
		if a.Default != "" {
			help = strings.TrimSpace(help + " (default " + a.Default + ")")
		}
		if a.option() && a.Many {
			help += "; repeat"
		}
		if !a.option() {
			if help != "" {
				words = append(words, []string{a.meta(), help})
			}
			continue
		}
		name := a.Name
		if a.Short != "" {
			name = a.Short + ", " + name
		}
		if a.Is != Switch {
			name += " " + a.meta()
		}
		options = append(options, []string{name, help})
	}
	s := fmt.Sprintf("%s [options]\n\n%s.\n\n", c.usage(), strings.ToUpper(c.Summary[:1])+c.Summary[1:])
	if len(words) > 0 {
		s += Table(words, "  ", 30) + "\n\n"
	}
	return s + "Options:\n" + Table(options, "  ", 30)
}

// Table aligns columns. A first cell longer than most (0: no matter how long) gets a line of its own.
func Table(rows [][]string, indent string, most int) string {
	var widths []int
	for _, r := range rows {
		for i, cell := range r {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			if n := utf8.RuneCountInString(cell); i > 0 || most == 0 || n <= most {
				widths[i] = max(widths[i], n)
			}
		}
	}
	var out []string
	for _, r := range rows {
		r = slices.Clone(r)
		if len(r) > 1 && utf8.RuneCountInString(r[0]) > widths[0] {
			out = append(out, indent+r[0])
			r[0] = ""
		}
		line := indent
		for i, cell := range r {
			line += cell + strings.Repeat(" ", widths[i]-min(widths[i], utf8.RuneCountInString(cell))+2)
		}
		out = append(out, strings.TrimRight(line, " "))
	}
	return strings.Join(out, "\n")
}

// What people and agents say instead. The answer names the right word; nothing is accepted silently.
var otherVerbs = map[string]string{
	"prune": "clean", "reclaim": "clean", "purge": "clean", "scan": "show", "usage": "show",
	"ls": "list", "status": "list show", "info": "show list", "get": "show", "view": "show", "describe": "show", "inspect": "show",
	"details": "show", "health": "show", "check": "doctor show list", "find": "list", "search": "list", "create": "add publish",
	"new": "add publish", "make": "add publish", "init": "add setup ready", "schedule": "add", "delete": "rm", "remove": "rm", "destroy": "rm",
	"drop": "rm", "forget": "rm", "unshare": "rm", "trash": "rm", "down": "stop", "pause": "stop", "disable": "stop", "kill": "stop",
	"up": "start", "resume": "start", "enable": "start", "restart": "start run", "restore": "start", "trigger": "run", "exec": "run",
	"deploy": "publish", "temp": "publish", "preview": "publish", "upload": "publish", "update": "set edit publish", "serve": "publish",
	"log": "logs", "history": "logs show", "revert": "rollback", "undo": "rollback", "expire": "keep", "extend": "keep", "setup": "ready",
	"install": "ready", "push": "share sync", "add": "set publish share join", "notify": "send", "download": "get", "edit": "set publish",
	"change": "edit set", "refresh": "pull sync",
}
var otherNouns = map[string]string{
	"storage": "disk", "space": "disk", "cleanup": "disk clean", "clean": "disk clean", "du": "disk show",
	"webhook": "hook", "event": "hook", "trigger": "hook", "task": "work", "agent": "work", "analytics": "posthog", "job": "cron", "actions": "runner", "workflow": "runner", "ci": "runner", "timer": "cron", "schedule": "cron", "notify": "phone send", "notification": "phone", "health": "machine show",
	"ready": "project ready", "setup": "machine setup", "join": "machine join", "doctor": "machine doctor", "update": "admin update",
	"open": "admin open", "key": "env", "secret": "env", "database": "db", "doc": "artifact",
	"file": "artifact", "report": "artifact", "preview": "site publish", "temp": "site publish", "deploy": "site publish",
	"host": "machine", "repo": "project", "process": "server", "port": "server", "container": "server", "emulator": "simulator", "android": "simulator", "sim": "simulator", "ios": "simulator", "iphone": "simulator",
}

func (t Commands) noNoun(word string, rest []string) error {
	one := strings.TrimSuffix(word, "s")
	right := ""
	noun, verb := "", ""
	if t.of(one) != nil {
		noun = one
	} else if said := otherNouns[word]; said != "" {
		noun, verb, _ = strings.Cut(said, " ")
	} else if said := otherNouns[one]; said != "" {
		noun, verb, _ = strings.Cut(said, " ")
	}
	if noun != "" {
		if verb == "" && len(rest) > 0 {
			verb = meant(rest[0], t.verbs(noun))
		}
		if right = "lynk " + noun; t.Find(noun, verb) != nil {
			right = t.Find(noun, verb).usage()
		}
	} else {
		var having []string
		for _, c := range t {
			if c.Verb == word && !c.Hidden && c.Noun != "admin" {
				having = append(having, "lynk "+c.Noun+" "+word)
			}
		}
		if right = strings.Join(having, ", or "); right == "" {
			var nouns []string
			for _, n := range Nouns {
				nouns = append(nouns, n[0])
			}
			if near := closest(word, nouns, 2); near != "" {
				right = "lynk " + near
			}
		}
	}
	s := fmt.Sprintf("there is no `lynk %s`.", word)
	if right != "" {
		s += " Did you mean: " + right
	}
	var nouns []string
	for _, n := range Nouns[:len(Nouns)-1] {
		nouns = append(nouns, n[0])
	}
	return unknown(s+"\n  it has: "+strings.Join(nouns, ", "), right)
}

var movedVerb = map[string]string{"machine clean": "lynk disk clean --dry-run"}
var movedOption = map[string]string{
	"machine set --keep":       "lynk disk set NAME --keep ITEM",
	"machine set --all-images": "lynk disk set NAME --all-images yes|no",
}

func (t Commands) noVerb(noun, word string, named bool) error {
	if dest := movedVerb[noun+" "+word]; dest != "" {
		text := fmt.Sprintf("%s %s moved to %s.", noun, word, dest)
		return &Problem{Code: "unknown_command", Text: text, Err: Wrong{text}, Next: []Next{{Command: dest}}}
	}
	verbs := t.verbs(noun)
	right := meant(word, verbs)
	if named && slices.Contains(verbs, "show") && slices.Contains(strings.Fields(otherVerbs[word]), "show") {
		right = "show"
	}
	s := fmt.Sprintf("%s has no `%s`.", noun, word)
	if right != "" {
		right = t.Find(noun, right).usage()
		s += " Did you mean: " + right
	}
	return unknown(s+"\n  it has: "+strings.Join(verbs, ", "), right)
}

func unknown(text, right string) error {
	p := &Problem{Code: "unknown_command", Text: text, Err: Wrong{text}}
	for _, suggestion := range strings.Split(right, ", or ") {
		if suggestion == "" {
			continue
		}
		fields := strings.Fields(suggestion)
		if len(fields) > 3 || len(fields) == 3 && !slices.Contains([]string{"list", "status", "show", "history"}, fields[2]) {
			suggestion = strings.Join(fields[:3], " ") + " --help"
		}
		p.Next = append(p.Next, Next{Command: suggestion})
	}
	return p
}

// meant is the verb that is there for one that is not.
func meant(word string, verbs []string) string {
	if slices.Contains(verbs, word) {
		return word
	}
	said := otherVerbs[word]
	if said == "" {
		said = otherVerbs[strings.TrimSuffix(word, "s")]
	}
	for _, x := range strings.Fields(said) {
		if slices.Contains(verbs, x) {
			return x
		}
	}
	return closest(word, verbs, 2)
}

// closest is the word with the fewest letters to change, at most so many and fewer than half of them.
func closest(word string, among []string, most int) string {
	best, at := "", min(most, len(word)/2)+1
	for _, x := range among {
		if n := distance(word, x); n < at {
			best, at = x, n
		}
	}
	return best
}

func distance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		before := row[0]
		row[0] = i + 1
		for j := range len(b) {
			cost := before
			if a[i] != b[j] {
				cost++
			}
			before = row[j+1]
			row[j+1] = min(cost, row[j]+1, row[j+1]+1)
		}
	}
	return row[len(b)]
}
