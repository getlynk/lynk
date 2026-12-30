package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
)

func Commands() []cli.Command {
	options := []cli.Arg{
		cli.Option("--repo", "OWNER/NAME", "whose jobs, or an organisation for all its repositories. Default: this project"),
		cli.Option("--label", "LABEL", "what workflows write after runs-on, default lynk, for a Mac lynk-mac"),
		cli.Option("--on", "MACHINE", "only here. Repeat for several. Default: whichever has room. any takes this back").Several(),
		cli.Option("--system", "", "a Linux container, or right on a Mac, default linux").Among("linux", "mac"),
		cli.Option("--arch", "", "only this kind of processor").Among("amd64", "arm64", "any"),
		cli.Count("--most", "jobs at the same time on all machines, default 2"),
		cli.Count("--cores", "processor cores for one job, default 4. 0 is no limit"),
		cli.Count("--memory", "memory for one job in GB, default 8. 0 is no limit"),
		cli.Option("--dockerfile", "FILE", "add your own tools (- for stdin). It starts with FROM lynk-runner. none takes it away"),
		cli.Option("--docker", "", "jobs can use Docker, default on").Among("on", "off"),
		cli.Option("--public", "", "allow a public repository, where strangers can propose code that runs here").Among("yes", "no"),
	}
	change := func(verb string) func(*cli.Ctx) error { return func(c *cli.Ctx) error { return edit(c, verb) } }
	return []cli.Command{
		{Noun: "runner", Verb: "add", Summary: "run GitHub Actions jobs on your machines", Args: append([]cli.Arg{cli.Name}, options...), Run: change("add")},
		{Noun: "runner", Verb: "set", Summary: "change any part of a runner", Args: append([]cli.Arg{cli.Name}, options...), Run: change("set")},
		{Noun: "runner", Verb: "list", Summary: "show all runners and what they do now", Run: list},
		{Noun: "runner", Verb: "show", Summary: "show a runner, its jobs and which machines can take them", Args: []cli.Arg{cli.Name}, Run: show},
		{Noun: "runner", Verb: "fix", Summary: "send an agent to the last failure", Args: []cli.Arg{cli.Name}, Run: fix},
		{Noun: "runner", Verb: "logs", Summary: "read what the latest run printed. The steps of a job are on GitHub", Args: []cli.Arg{cli.Name, cli.Option("--id", "ID", "run from runner show")}, Run: logs},
		{Noun: "runner", Verb: "stop", Summary: "take no new jobs. They wait at GitHub", Args: []cli.Arg{cli.Name}, Run: change("stop")},
		{Noun: "runner", Verb: "start", Summary: "take jobs again", Args: []cli.Arg{cli.Name}, Run: change("start")},
		{Noun: "runner", Verb: "rm", Summary: "remove a runner, here and at GitHub", Args: []cli.Arg{cli.Name, cli.Yes("--now", "end the jobs that run now")}, Run: rm},
		{Noun: "admin", Verb: "runner-log", Hidden: true, Args: []cli.Arg{cli.Word("id", "ID", "")}, Run: log},
	}
}

var ownImage = regexp.MustCompile(`(?mi)^\s*FROM\s+` + baseImage + `(:latest)?(\s|$)`)

func edit(c *cli.Ctx, verb string) error {
	name := c.Text("name")
	if err := settings.GoodName(name); err != nil {
		return err
	}
	f, err := c.Node.Newest(c)
	if err != nil {
		return err
	}
	old, err := f.Runner(name)
	def := old
	switch {
	case verb == "add" && !errors.Is(err, settings.ErrNone):
		return cli.Fix("already_exists", "that runner already exists", "lynk runner set "+name, false)
	case verb == "add":
		def = settings.Runner{Name: name, Most: 2, Cores: 4, Memory: 8}
	case err != nil:
		return err
	}
	if verb == "stop" || verb == "start" {
		def.Paused = verb == "stop"
	}
	if c.Has("--repo") {
		def.Repo = c.Text("--repo")
	} else if verb == "add" {
		p, ok := project.Of(c, c.Node, c.Dir)
		if !ok {
			return errors.New("say whose jobs: --repo OWNER/NAME")
		}
		def.Repo = p.Repo
	}
	def.Repo = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(def.Repo, "https://github.com/"), "git@github.com:"), ".git")
	if c.Has("--system") {
		def.System = strings.TrimPrefix(c.Text("--system"), "linux")
	}
	if c.Has("--label") {
		def.Label = c.Text("--label")
	} else if def.Label == "" {
		if def.Label = "lynk"; def.System == "mac" {
			def.Label = "lynk-mac"
		}
	}
	if c.Has("--on") {
		if def.On = c.All("--on"); slices.Contains(def.On, "any") {
			def.On = nil
		}
	}
	if c.Has("--arch") {
		def.Arch = strings.TrimPrefix(c.Text("--arch"), "any")
	}
	for flag, p := range map[string]*int{"--most": &def.Most, "--cores": &def.Cores, "--memory": &def.Memory} {
		if c.Has(flag) {
			*p = c.Int(flag)
		}
	}
	if c.Has("--docker") {
		def.NoDocker = c.Text("--docker") == "off"
	}
	if c.Has("--public") {
		def.Public = c.Text("--public") == "yes"
	}
	files := map[string]string{}
	if path := c.Text("--dockerfile"); path == "none" {
		files["runners/"+name+".Dockerfile"] = ""
	} else if path != "" {
		read := func() ([]byte, error) { return os.ReadFile(path) }
		if path == "-" {
			read = func() ([]byte, error) { return io.ReadAll(c.In) }
		}
		raw, err := read()
		if err != nil {
			return err
		}
		if !ownImage.Match(raw) {
			return errors.New("start your Dockerfile with FROM " + baseImage + ". It has Ubuntu, Docker, Git and GitHub's runner")
		}
		files["runners/"+name+".Dockerfile"] = string(raw)
	}
	if err := validate(def, f); err != nil {
		return err
	}
	if verb == "add" && !c.Has("--arch") && def.System != "mac" {
		if kinds := kinds(c, def); len(kinds) > 1 {
			def.Arch = "amd64"
			c.Note("Your machines have both kinds of processor. Jobs go to amd64, as on GitHub. Change it with --arch arm64 or any.")
		}
	}
	files["runners/"+name+".yaml"] = settings.Encode(def)
	if _, err := c.Node.SaveFrom(c, settings.Change{Base: f.Rev, By: c.By, Why: verb + " runner " + name, Files: files}); err != nil {
		return err
	}
	c.Set("runner", def)
	if verb != "add" && (!strings.EqualFold(old.Repo, def.Repo) || !strings.EqualFold(old.Label, def.Label)) {
		leave(c, old)
	}
	if def.Paused {
		c.Say("%s takes no new jobs. They wait at GitHub, for a day at most.", name)
		return nil
	}
	if problem := connected(c, def); problem != "" {
		c.Say("Saved %s, but it takes no jobs yet.", name)
		c.Note("%s", problem)
		c.Next("lynk runner show "+name, "Check the runner before retrying.", false)
		c.Attention()
		return nil
	}
	c.Say("%s takes the jobs of %s, at most %d at once.", name, def.Repo, def.Most)
	if verb == "add" || old.Label != def.Label {
		c.Say("In a workflow: runs-on: %s", def.Label)
	}
	if def.Public && !def.NoDocker {
		c.Note("Jobs of a public repository get no Docker, and nothing is kept between them.")
	}
	if ready, why := fits(c, def); !ready {
		c.Note("No machine can take a job now: %s", why)
		c.Attention()
	}
	return nil
}

func told(ctx context.Context, n *node.Node) (states map[string]State, runs []Run, looks map[string]node.Look, err error) {
	if looks, err = n.Looks(ctx); err != nil {
		return
	}
	hub := n.Settings().Network().Hub
	for name, l := range looks {
		var t Told
		l.Part("runners", &t)
		if name == hub {
			states = t.States
		}
		for _, r := range t.Runs {
			if r.Machine = name; !l.Away {
				runs = append(runs, r)
			}
		}
	}
	runs = append([]Run{}, runs...)
	slices.SortFunc(runs, func(a, b Run) int { return a.Since.Compare(b.Since) })
	return
}

// connected waits a moment for GitHub's answer, so that a missing right shows at once.
func connected(c *cli.Ctx, def settings.Runner) string {
	time.Sleep(time.Second) // what it says before may be of the old definition
	for range 20 {
		if states, _, _, err := told(c, c.Node); err == nil {
			if s := states[def.Name]; s.Listening || s.Problem != "" {
				return s.Problem
			}
		}
		select {
		case <-c.Done():
			return ""
		case <-time.After(500 * time.Millisecond):
		}
	}
	return "GitHub has not answered yet."
}

func kinds(c *cli.Ctx, def settings.Runner) map[string]bool {
	out := map[string]bool{}
	looks, _ := c.Node.Looks(c)
	f := c.Node.Settings()
	for name, l := range looks {
		var facts machine.Facts
		if m, _ := f.Machine(name); l.Part("machine", &facts) && facts.Tools["docker"].OK && facts.Groups["runners"].Use && m.Name != "" && (len(def.On) == 0 || slices.Contains(def.On, name)) {
			out[archOf(facts.Arch)] = true
		}
	}
	return out
}

// fits asks where a job would go now.
func fits(c *cli.Ctx, def settings.Runner) (bool, string) {
	looks, err := c.Node.Looks(c)
	if err != nil {
		return false, err.Error()
	}
	choice, err := machine.Place(c, c.Node, need(def, unfit(def, looks), nil))
	if err != nil {
		return false, err.Error()
	}
	return true, choice.Why
}

func leave(c *cli.Ctx, old settings.Runner) {
	if err := c.Node.JSON(c, c.Node.Settings().Network().Hub, "POST", "/runner/leave", old, nil); err != nil {
		c.Note("GitHub still knows the label %s of %s: %s", old.Label, old.Repo, err)
		c.Attention()
	}
}

func list(c *cli.Ctx) error {
	states, runs, _, err := told(c, c.Node)
	if err != nil {
		return err
	}
	defs := c.Node.Settings().Runners()
	rows := [][]string{}
	for _, def := range defs {
		rows = append(rows, []string{def.Name, def.Repo, "runs-on: " + def.Label, status(def, states[def.Name], runs)})
	}
	if len(rows) == 0 {
		c.Say("No runners. lynk runner add NAME --repo OWNER/NAME")
	} else {
		c.Table(rows)
	}
	c.Set("runners", defs)
	c.Set("states", states)
	c.Set("runs", runs)
	return nil
}

func status(def settings.Runner, s State, runs []Run) string {
	busy := 0
	for _, r := range runs {
		if r.Runner == def.Name && r.State != "failed" {
			busy++
		}
	}
	text := "ready"
	switch {
	case s.Problem != "":
		text = s.Problem
	case def.Paused:
		text = "paused"
	case !s.Listening:
		text = "connecting"
	case len(s.Jobs) > 0 && s.Jobs[0].Result != "":
		text = "ready, last job " + s.Jobs[0].Result
	}
	if busy > 0 {
		if text = fmt.Sprintf("%d running", busy); def.Paused {
			text += ", paused"
		}
	}
	if s.Waiting > 0 {
		text += fmt.Sprintf(", %d waiting: %s", s.Waiting, s.Why)
	}
	return text
}

func show(c *cli.Ctx) error {
	name := c.Text("name")
	f := c.Node.Settings()
	def, err := f.Runner(name)
	if err != nil {
		return err
	}
	states, runs, _, err := told(c, c.Node)
	if err != nil {
		return err
	}
	runs = slices.DeleteFunc(runs, func(r Run) bool { return r.Runner != name })
	s := states[name]
	c.Say("%s\n%s", status(def, s, runs), strings.TrimSpace(settings.Encode(def)))
	own := f.Data["runners/"+name+".Dockerfile"]
	if own != "" {
		c.Say("\n%s", strings.TrimSpace(own))
	}
	ready, why := fits(c, def)
	c.Say("\nIn a workflow: runs-on: %s\nNext job: %s", def.Label, why)
	for _, r := range runs {
		c.Say("%s", strings.TrimSpace(fmt.Sprintf("%s  %s on %s since %s  %s", r.ID, r.State, r.Machine, r.Since.Local().Format(time.TimeOnly), r.Problem)))
	}
	if len(s.Jobs) > 0 {
		c.Say("\nJobs:")
	}
	for _, j := range s.Jobs {
		result, took := j.Result, ""
		if result == "" {
			result = "running"
		} else if !j.Start.IsZero() {
			took = " after " + j.End.Sub(j.Start).Round(time.Second).String()
		}
		c.Say("%s  %s / %s  %s%s  %s  %s", j.Repo, j.Workflow, j.Name, result, took, strings.TrimSpace(j.Machine+" "+j.Run), j.Link)
	}
	c.Set("runner", def)
	c.Set("dockerfile", own)
	c.Set("state", s)
	c.Set("runs", runs)
	c.Set("ready", ready)
	c.Set("next_job", why)
	return nil
}

// LastFailure identifies the same run on the page and in the command.
func LastFailure(runs []Run, name string) string {
	var last Run
	for _, r := range runs {
		if r.Runner == name && (r.State == "failed" || r.Problem != "") && (last.ID == "" || r.Since.After(last.Since)) {
			last = r
		}
	}
	return last.ID
}

func fix(c *cli.Ctx) error {
	name := c.Text("name")
	f := c.Node.Settings()
	if _, err := f.Runner(name); err != nil {
		return err
	}
	if hub := f.Network().Hub; hub != c.Node.Name {
		return c.Remote(hub, "runner", "fix", name)
	}
	states, runs, _, err := told(c, c.Node)
	if err != nil {
		return err
	}
	t := notify.Trouble{Key: "runner/" + name, Title: "Runner " + name + " needs attention", Show: "lynk runner show " + name}
	t.Run = LastFailure(runs, name)
	if states[name].Problem == "" && t.Run == "" {
		return errors.New("nothing is failing")
	}
	return notify.FixCommand(c, t)
}

func logs(c *cli.Ctx) error {
	name := c.Text("name")
	if _, err := c.Node.Settings().Runner(name); err != nil {
		return err
	}
	states, runs, _, err := told(c, c.Node)
	if err != nil {
		return err
	}
	type place struct{ id, machine string }
	var all []place // newest first
	for _, r := range slices.Backward(runs) {
		if r.Runner == name {
			all = append(all, place{r.ID, r.Machine})
		}
	}
	for _, j := range states[name].Jobs {
		if j.Run != "" && j.Machine != "" {
			all = append(all, place{j.Run, j.Machine})
		}
	}
	i := 0
	if id := c.Text("--id"); id != "" {
		i = slices.IndexFunc(all, func(p place) bool { return p.id == id })
	}
	if i < 0 || len(all) == 0 {
		return cli.Fix("run_missing", "no such run", "lynk runner show "+name, false)
	}
	if all[i].machine == c.Node.Name {
		return printLog(c, all[i].id)
	}
	return c.Remote(all[i].machine, "admin", "runner-log", all[i].id)
}

func log(c *cli.Ctx) error { return printLog(c, c.Text("id")) }
func printLog(c *cli.Ctx, id string) error {
	if !idName.MatchString(id) {
		return cli.Fix("run_missing", "choose a run from the runner history", "lynk runner show NAME", false)
	}
	if file, err := os.Open(logFile(c.Node, id)); err == nil {
		defer file.Close()
		_, err = io.Copy(c.Out, file)
		return err
	}
	cmd := docker.Command(c, c.Node, "logs", baseImage+"-"+id)
	cmd.Stdout, cmd.Stderr = c.Out, c.Out
	if cmd.Run() != nil {
		return errors.New("nothing is kept of that run")
	}
	return nil
}

func rm(c *cli.Ctx) error {
	name := c.Text("name")
	f, err := c.Node.Newest(c)
	if err != nil {
		return err
	}
	def, err := f.Runner(name)
	if err != nil {
		return err
	}
	_, runs, _, err := told(c, c.Node)
	if err != nil {
		return err
	}
	runs = slices.DeleteFunc(runs, func(r Run) bool { return r.Runner != name || r.State == "failed" })
	if len(runs) > 0 && !c.Has("--now") {
		return cli.Fix("runner_busy", fmt.Sprintf("%d of its jobs run now. Wait for them or end them now", len(runs)), "lynk runner rm "+name+" --now", true)
	}
	if _, err := c.Node.SaveFrom(c, settings.Change{Base: f.Rev, By: c.By, Why: "rm runner " + name, Files: map[string]string{"runners/" + name + ".yaml": "", "runners/" + name + ".Dockerfile": ""}}); err != nil {
		return err
	}
	for _, r := range runs {
		if err := c.Node.JSON(c, r.Machine, "POST", "/runner/stop", order{ID: r.ID}, nil); err != nil {
			c.Note("%s on %s: %s", r.ID, r.Machine, err)
			c.Attention()
		}
	}
	leave(c, def)
	c.Say("Removed %s.", name)
	return nil
}
