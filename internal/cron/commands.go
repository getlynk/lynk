package cron

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
)

const readmeHelp = "use --readme FILE (- for stdin). Use at least 15 words, 10 different. Explain what runs, why, what it reads and writes, what failure means and how to fix it"

var place = machine.Place

func init() {
	settings.Check("crons", func(f settings.Files, name string) error {
		c, err := f.Cron(name)
		if err != nil {
			return err
		}
		return validate(c, f)
	})
}

func validate(c settings.Cron, f settings.Files) error {
	if err := settings.GoodName(c.Name); err != nil {
		return err
	}
	if _, err := f.Machine(c.On); err != nil {
		return err
	}
	words := strings.Fields(strings.ToLower(c.Readme))
	distinct := map[string]bool{}
	for _, word := range words {
		distinct[word] = true
	}
	if len(words) < 15 || len(distinct) < 10 {
		return errors.New(readmeHelp)
	}
	if strings.TrimSpace(c.Command) == "" {
		return errors.New("give a command to run")
	}
	if err := notify.CheckSecret("command", c.Command); err != nil {
		return err
	}
	if err := notify.CheckSecret("readme", c.Readme); err != nil {
		return err
	}
	if c.Timeout != "" {
		d, err := time.ParseDuration(c.Timeout)
		if err != nil || d <= 0 {
			return errors.New("give a positive timeout such as 30m or 1h")
		}
	}
	if !slices.Contains([]string{"", "tell", "fix", "nothing"}, c.OnFail) {
		return errors.New("on_fail must be tell, fix or nothing")
	}
	if !slices.Contains([]string{"", "run", "skip"}, c.Missed) {
		return errors.New("missed must be run or skip")
	}
	_, err := Next(c.When, zone(c, f), time.Now(), 1)
	return err
}

func Commands() []cli.Command {
	options := []cli.Arg{
		cli.Option("--on", "MACHINE", "choose where it runs"),
		cli.Option("--zone", "ZONE", "time zone, default network zone"),
		cli.Option("--timeout", "TIME", "stop after this long, default 1h"),
		cli.Option("--on-fail", "", "what to do on failure, default tell").Among("tell", "fix", "nothing"),
		cli.Option("--missed", "", "when this machine was away, default skip").Among("run", "skip"),
		cli.Option("--project", "PROJECT", "use this project's folder"),
		cli.Option("--dir", "FOLDER", "in the project or home folder, or an absolute path"),
	}
	when := cli.Option("--when", "SCHEDULE", "five cron fields or @daily and the like")
	readme := cli.Option("--readme", "FILE", readmeHelp)
	list := []cli.Command{
		{Noun: "cron", Verb: "add", Summary: "schedule a command", Args: append([]cli.Arg{cli.Name, when.Must(), readme.Must()}, options...), Tail: "COMMAND", Run: func(c *cli.Ctx) error { return edit(c, "add") }},
		{Noun: "cron", Verb: "set", Summary: "change any part of a cron", Args: append([]cli.Arg{
			cli.Name, when, readme,
			cli.Option("--name", "NAME", "rename it"),
			cli.Option("--command", "COMMAND", "replace the shell command"),
			cli.Option("--paused", "", "pause or resume").Among("on", "off"),
		}, options...), Run: func(c *cli.Ctx) error { return edit(c, "set") }},
		{Noun: "cron", Verb: "list", Summary: "show all crons and their last results", Run: show},
		{Noun: "cron", Verb: "show", Summary: "show a cron, its readme and recent and upcoming runs", Args: []cli.Arg{cli.Name}, Run: show},
		{Noun: "admin", Verb: "cron-run", Hidden: true, Args: []cli.Arg{cli.Name}, Run: run},
		{Noun: "admin", Verb: "cron-local", Hidden: true, Args: []cli.Arg{cli.Name, cli.Word("action", "ACTION", "").Among("logs", "run", "fix"), cli.Option("--id", "ID", "run id")}, Run: local},
	}
	for _, item := range []struct{ verb, summary string }{
		{"fix", "send an agent to the last failure"}, {"run", "run now and stream the output"}, {"logs", "read output from the latest run or --id ID"},
		{"stop", "pause future runs"}, {"start", "resume on the next scheduled date"}, {"move", "move to another machine"}, {"rm", "remove a cron and keep its history"},
	} {
		args := []cli.Arg{cli.Name}
		if item.verb == "move" {
			args = append(args, cli.Word("machine", "MACHINE", ""))
		}
		if item.verb == "move" || item.verb == "rm" {
			args = append(args, cli.Yes("--gone", "its machine is gone for good: don't wait for it"))
		}
		if item.verb == "logs" {
			args = append(args, cli.Option("--id", "ID", "run from cron show"))
		}
		list = append(list, cli.Command{Noun: "cron", Verb: item.verb, Summary: item.summary, Args: args, Run: func(c *cli.Ctx) error {
			if item.verb == "fix" || item.verb == "run" || item.verb == "logs" {
				return route(c, item.verb)
			}
			return edit(c, item.verb)
		}})
	}
	return list
}

var simple = regexp.MustCompile(`^[a-zA-Z0-9_./:@%+,=-]+$`)

// Line quotes arguments for the shell. A single argument is a shell command.
func Line(argv []string) string {
	if len(argv) == 1 {
		return argv[0]
	}
	words := slices.Clone(argv)
	for i, v := range words {
		if !simple.MatchString(v) {
			words[i] = "'" + strings.ReplaceAll(v, "'", "'\\''") + "'"
		}
	}
	return strings.Join(words, " ")
}

func edit(c *cli.Ctx, verb string) error {
	name := c.Text("name")
	if err := settings.GoodName(name); err != nil {
		return err
	}
	f, err := c.Node.Newest(c)
	if err != nil {
		return err
	}
	old, err := f.Cron(name)
	if verb == "add" {
		if !errors.Is(err, settings.ErrNone) {
			return cli.Fix("already_exists", "that cron already exists", "lynk cron set "+name, false)
		}
		old = settings.Cron{Name: name}
	} else if err != nil {
		return err
	}
	def := old
	if verb == "add" {
		def.Command = Line(c.Rest)
		if !c.Has("--project") && !c.Has("--dir") {
			if p, ok := project.Of(c, c.Node, c.Dir); ok {
				def.Project = p.Name
				if dir, err := project.Folder(c.Node, p.Name); err == nil {
					if rel, err := filepath.Rel(dir, c.Dir); err == nil && filepath.IsLocal(rel) {
						def.Dir = rel
					}
				}
			} else if rel, ok := c.Node.FromHome(c.Dir); ok {
				def.Dir = rel
			} else {
				def.Dir = c.Dir
			}
		}
	}
	for flag, p := range map[string]*string{
		"--name": &def.Name, "--on": &def.On, "--when": &def.When, "--zone": &def.Zone,
		"--timeout": &def.Timeout, "--missed": &def.Missed, "--on-fail": &def.OnFail,
		"--project": &def.Project, "--command": &def.Command, "--dir": &def.Dir,
	} {
		if c.Has(flag) {
			*p = c.Text(flag)
		}
	}
	if c.Has("--paused") {
		def.Paused = c.Text("--paused") == "on"
	}
	switch verb {
	case "move":
		def.On = c.Text("machine")
	case "start":
		def.Paused = false
	case "stop":
		def.Paused = true
	}
	if path := c.Text("--readme"); c.Has("--readme") {
		var b []byte
		if path == "-" {
			b, err = io.ReadAll(c.In)
		} else {
			b, err = os.ReadFile(path)
		}
		if err != nil {
			return err
		}
		def.Readme = string(b)
	}
	if verb == "add" || def.On != old.On {
		choice, err := place(c, c.Node, machine.Need{Group: "crons", Only: def.On})
		if err != nil {
			return err
		}
		if c.Set("placement", choice); def.On == "" {
			c.Say("%s", choice.Why)
		}
		def.On = choice.Machine
	}
	if def.Name != name && slices.Contains(f.Names("crons"), def.Name) {
		return errors.New("that name is already taken")
	}
	if verb != "rm" {
		if err := validate(def, f); err != nil {
			return err
		}
		if verb == "add" || old.On != def.On || old.Command != def.Command || old.Project != def.Project || old.Dir != def.Dir || old.Paused && !def.Paused {
			if err := c.Node.JSON(c, def.On, "POST", "/cron/check", def, nil); err != nil {
				return err
			}
		}
	}
	if err := saveEdit(c, verb, f, old, def); err != nil {
		return err
	}
	if verb == "rm" {
		c.Say("Removed %s. Its history stays on %s.", name, old.On)
		return nil
	}
	c.Set("cron", def)
	if c.Has("--gone") {
		c.Note("If %s comes back, it can run %s once more before it hears of this.", old.On, name)
	}
	// Make an immediate "cron run" after "add" use the saved definition.
	for _, machine := range slices.Compact([]string{def.On, c.Node.Name}) {
		if err := awaitCopy(c, machine, def); err != nil {
			c.Note("Saved %s. %s has not confirmed the change yet.", def.Name, machine)
			c.Attention()
		}
	}
	return upcoming(c, def, f)
}

// A move, rename or removal must drain the original definition. Resuming
// also waits for the source to see the pause and discard the old cursor.
func saveEdit(c *cli.Ctx, verb string, f settings.Files, old, def settings.Cron) error {
	name := old.Name
	changes := map[string]string{"crons/" + name + ".yaml": "", "crons/" + name + ".md": ""}
	if verb != "rm" {
		changes["crons/"+def.Name+".yaml"] = settings.Encode(def)
		changes["crons/"+def.Name+".md"] = def.Readme
	}
	transfer := verb == "rm" || old.On != def.On || old.Name != def.Name
	paused := false
	if verb != "add" && (transfer || old.Paused && !def.Paused) {
		var err error
		if c.Has("--gone") {
			err = c.Node.JSON(c, old.On, "POST", "/cron/idle/"+name, nil, nil)
			if !errors.Is(err, node.ErrAway) {
				if err != nil {
					return err
				}
				return c.Gone("cron", nil)
			}
		} else {
			f, err = drain(c, c.Node, f, old, c.By)
			current, _ := f.Cron(name)
			paused = !old.Paused && current.Paused
			if err != nil {
				if paused {
					return undoPause(c, c.Node, f, old, c.By, err)
				}
				if (verb == "move" || verb == "rm") && errors.Is(err, node.ErrAway) {
					return c.Gone("cron", err)
				}
				return err
			}
		}
	}
	_, err := c.Node.SaveFrom(c, settings.Change{Base: f.Rev, By: c.By, Why: verb + " cron " + name, Files: changes})
	if err != nil && paused {
		return undoPause(c, c.Node, f, old, c.By, err)
	}
	return err
}

func undoPause(ctx context.Context, n *node.Node, f settings.Files, old settings.Cron, by string, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
	defer cancel()
	_, err := n.SaveFrom(ctx, settings.Change{Base: f.Rev, By: by, Why: "Undo pause of " + old.Name, Files: map[string]string{"crons/" + old.Name + ".yaml": settings.Encode(old)}})
	if err != nil {
		return &cli.Problem{Code: "cron_paused", Text: fmt.Sprintf("%s. %s is paused now. Start it with: lynk cron start %s", cause, old.Name, old.Name), Err: cause, Next: []cli.Next{{Command: "lynk cron start " + old.Name, Ask: true}}}
	}
	return fmt.Errorf("%w. Restored the schedule of %s", cause, old.Name)
}

func awaitCopy(c *cli.Ctx, machine string, def settings.Cron) error {
	ctx, cancel := context.WithTimeout(c, 5*time.Second)
	defer cancel()
	for {
		var ready bool
		if err := c.Node.JSON(ctx, machine, "POST", "/cron/ready", def, &ready); err != nil || ready {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func upcoming(c *cli.Ctx, def settings.Cron, f settings.Files) error {
	z := zone(def, f)
	description, err := Describe(def.When)
	if err != nil {
		return err
	}
	c.Set("description", description)
	c.Say("%s on %s, %s (%s), %s", def.Name, def.On, description, def.When, z)
	if def.Paused {
		c.Say("Paused.")
		return nil
	}
	runs, err := Next(def.When, z, time.Now(), 5)
	if err != nil {
		return err
	}
	c.Set("upcoming", runs)
	for _, t := range runs {
		c.Say("  %s", t.Format("Mon 2006-01-02 15:04 MST -0700"))
	}
	return nil
}

func show(c *cli.Ctx) error {
	f := c.Node.Settings()
	looks, err := c.Node.Looks(c)
	if err != nil {
		return err
	}
	crons := f.Crons()
	if c.Has("name") {
		def, err := f.Cron(c.Text("name"))
		if err != nil {
			return err
		}
		crons = []settings.Cron{def}
	}
	states := Told{}
	for _, def := range crons {
		look, ok := looks[def.On]
		var told Told
		look.Part("crons", &told)
		s := told[def.Name]
		states[def.Name] = s
		status := "waiting"
		if len(s.Last) > 0 {
			status = fmt.Sprintf("exit %d", s.Last[0].Exit)
		}
		if s.Running != nil {
			status = "running"
		}
		if s.Problem != "" {
			status += " " + s.Problem
		}
		if def.Paused {
			status += " paused"
		}
		if !ok || look.Away {
			status += " (machine away)"
		}
		if !c.Has("name") {
			next := ""
			if !s.Next.IsZero() && !def.Paused {
				next = " next " + s.Next.Format(time.RFC3339)
			}
			c.Say("%s  %s  %s  %s%s", def.Name, def.On, def.When, status, next)
			continue
		}
		c.Set("cron", def)
		c.Set("state", s)
		c.Set("away", !ok || look.Away)
		c.Say("%s\n%s\n%s", status, settings.Encode(def), def.Readme)
		var agents notify.Told
		if look.Part("agents", &agents) {
			if a := agents.Current("cron/" + def.Name); a != nil {
				c.Set("agent", a)
				if a.Thread != "" {
					c.Say("Agent: %s", a.Link)
				} else {
					c.Say("No agent was sent. %s", a.Why)
				}
			} else if len(s.Last) > 0 && s.Last[0].Exit != 0 {
				c.Set("agent", nil)
				c.Say("No agent was sent")
			}
		}
		if err := upcoming(c, def, f); err != nil {
			return err
		}
		if s.Running != nil {
			c.Say("Running %s by %s", s.Running.ID, s.Running.By)
		}
		for _, r := range s.Last {
			c.Say("%s  %s  exit %d  %s  %s", r.ID, r.By, r.Exit, r.Duration.Round(time.Millisecond), r.Why)
		}
	}
	c.Set("crons", crons)
	c.Set("states", states)
	return nil
}

func route(c *cli.Ctx, action string) error {
	def, err := c.Node.Settings().Cron(c.Text("name"))
	if err != nil {
		return err
	}
	if def.On == c.Node.Name {
		return perform(c, def, action)
	}
	args := []string{"admin", "cron-local", def.Name, action}
	if c.Has("--id") {
		args = append(args, "--id", c.Text("--id"))
	}
	return c.Remote(def.On, args...)
}

func local(c *cli.Ctx) error {
	def, err := c.Node.Settings().Cron(c.Text("name"))
	if err != nil {
		return err
	}
	if def.On != c.Node.Name {
		return cli.Fix("cron_moved", "the cron has moved", "lynk cron show "+def.Name, false)
	}
	return perform(c, def, c.Text("action"))
}

func perform(c *cli.Ctx, def settings.Cron, action string) error {
	j := job{c.Node, def}
	if action == "logs" || action == "fix" {
		var h history
		if err := read(j.path("history.json"), &h); err != nil {
			return err
		}
		if action == "fix" {
			if len(h.Last) == 0 {
				return errors.New("no runs yet")
			}
			if h.Last[0].Exit == 0 {
				return errors.New("the last run worked")
			}
			return notify.FixCommand(c, j.trouble(h.Last[0]))
		}
		id := c.Text("--id")
		if id == "" {
			if h.Running != nil {
				id = h.Running.ID
			} else if len(h.Last) > 0 {
				id = h.Last[0].ID
			} else {
				return errors.New("no runs yet")
			}
		}
		if _, err := time.Parse(idFormat, id); err != nil {
			return cli.Fix("run_missing", "choose a run ID", "lynk cron show "+def.Name, false)
		}
		file, err := os.Open(j.path(id + ".log"))
		if err != nil {
			return err
		}
		defer file.Close()
		_, err = io.Copy(c.Out, file)
		return err
	}
	id := newID()
	cmd, err := j.launch(c.By, id)
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	err = j.stream(c, c.Out, id, done)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		var h history
		if read(j.path("history.json"), &h) == nil && len(h.Last) > 0 && h.Last[0].ID == id {
			c.Note("%s", h.Last[0].Why)
			return cli.Exit(exit.ExitCode())
		}
		return errors.New("could not start a run. Check whether it is running or has moved")
	}
	return err
}
