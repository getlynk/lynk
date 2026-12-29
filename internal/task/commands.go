package task

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/site"
)

func Commands() []cli.Command {
	key := cli.Option("--key", "KEY", "1 to 128 letters, digits or . _ / -. Reuse it to get the same turn")
	edit := func(add bool) []cli.Arg {
		p := cli.Option("--prompt", "FILE|-", "the owner's instructions")
		if add {
			p = p.Must()
		}
		return []cli.Arg{cli.Name, p,
			cli.Option("--kind", "KIND", "locked text (default) or a full agent").Among("text", "agent"),
			cli.Option("--project", "NAME", "an agent works in a new worktree here"),
			cli.Option("--model", "PROVIDER/MODEL", "text uses "+defaultModel+" by default"),
			cli.Option("--shape", "FILE|-", "JSON Schema of the answer. Use an empty value to return to {\"text\":\"...\"}"),
			cli.Option("--site", "NAME", "set all sites allowed to ask. Repeat for more, or use an empty value to clear").Several(),
			cli.Count("--a-day", "starts in 24 hours, normally 50"),
			cli.Option("--timeout", "TIME", "normally 20m for text or 4h for an agent")}
	}
	return []cli.Command{
		{Noun: "task", Verb: "add", Summary: "give an app a task it can ask for", Args: edit(true), Run: change("add")},
		{Noun: "task", Verb: "set", Summary: "change what a task does or who can ask", Args: edit(false), Run: change("set")},
		{Noun: "task", Verb: "list", Summary: "list tasks and their limits", Run: list},
		{Noun: "task", Verb: "show", Summary: "show instructions and recent turns, or one answer by key", Args: []cli.Arg{cli.Name, key}, Run: show},
		{Noun: "task", Verb: "run", Summary: "ask once and get a key or wait for the answer", Args: []cli.Arg{cli.Name, key,
			cli.Option("--say", "TEXT", "what the caller asks for, up to 10 KB"),
			cli.Option("--data", "FILE|-", "text from outside, up to 200 KB"),
			cli.Option("--after", "KEY", "continue the last turn of this task in the same thread"),
			cli.Yes("--wait", "wait for the checked answer")}, Run: ask},
		{Noun: "task", Verb: "stop", Summary: "stop new requests", Args: []cli.Arg{cli.Name}, Run: change("stop")},
		{Noun: "task", Verb: "start", Summary: "allow requests again", Args: []cli.Arg{cli.Name}, Run: change("start")},
		{Noun: "task", Verb: "rm", Summary: "remove a task and its instructions", Args: []cli.Arg{cli.Name}, Run: change("rm")},
	}
}

func read(c *cli.Ctx, flag string) (string, error) {
	file := c.Text(flag)
	if file == "" {
		return "", nil
	}
	var r io.Reader = c.In
	if flag == "--shape" && strings.HasPrefix(file, "json:") {
		r = strings.NewReader(strings.TrimPrefix(file, "json:"))
	} else if file != "-" {
		f, err := os.Open(file)
		if err != nil {
			return "", err
		}
		defer f.Close()
		r = f
	}
	b, err := io.ReadAll(io.LimitReader(r, maxData+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxData || !utf8.Valid(b) {
		return "", fmt.Errorf("give %s up to 200 KB of UTF-8 text", flag)
	}
	return string(b), nil
}

func change(verb string) func(*cli.Ctx) error {
	return func(c *cli.Ctx) error {
		name := c.Text("name")
		if err := settings.GoodName(name); err != nil {
			return err
		}
		if c.Text("--shape") == "-" && c.Text("--prompt") == "-" {
			return errors.New("only one file can come from stdin")
		}
		prompt, err := read(c, "--prompt")
		if err != nil {
			return err
		}
		schema, err := read(c, "--shape")
		if err != nil {
			return err
		}
		if c.Text("--shape") != "" && strings.TrimSpace(schema) == "" {
			return errors.New("give a nonempty JSON Schema file")
		}
		var redeploy []string
		f, err := c.Node.Save(c, c.By, "task "+verb+" "+name, func(f settings.Files) (map[string]string, error) {
			redeploy = nil
			t, err := f.Task(name)
			if verb == "add" {
				if err == nil {
					return nil, cli.Fix("already_exists", "that task exists", "lynk task set "+name, false)
				}
				if !errors.Is(err, settings.ErrNone) {
					return nil, err
				}
			} else if err != nil {
				return nil, err
			}
			base := "tasks/" + name
			changes := map[string]string{}
			switch verb {
			case "rm":
				return map[string]string{base + ".yaml": "", base + ".md": ""}, nil
			case "stop", "start":
				t.Paused = verb == "stop"
			default:
				if c.Has("--prompt") {
					t.Prompt = prompt
				}
				if c.Has("--shape") {
					t.Shape = schema
				}
				if c.Has("--kind") {
					if c.Text("--kind") != t.Kind {
						t.Timeout = ""
					}
					t.Kind = c.Text("--kind")
				}
				if c.Has("--project") {
					t.Project = c.Text("--project")
				}
				if c.Has("--model") {
					t.Model = c.Text("--model")
				}
				if c.Has("--timeout") {
					t.Timeout = c.Text("--timeout")
				}
				if c.Has("--a-day") {
					t.ADay = c.Int("--a-day")
					if t.ADay < 1 {
						return nil, errors.New("use --a-day 1 or more")
					}
				}
				if c.Has("--site") {
					t.Sites = slices.DeleteFunc(slices.Clone(c.All("--site")), func(s string) bool { return s == "" })
				}
			}
			t = defaults(t)
			if err := check(f, t); err != nil {
				return nil, err
			}
			for _, n := range t.Sites {
				s, _ := site.Get(f, n)
				if s.Salt == "" {
					changes["sites/"+n+".yaml"] = settings.Encode(site.WithSalt(s))
					if s.Kind == "container" || s.Kind == "stack" {
						redeploy = append(redeploy, n)
					}
				}
			}
			changes[base+".yaml"] = settings.Encode(t)
			changes[base+".md"] = t.Prompt
			return changes, nil
		})
		if err != nil {
			return err
		}
		if verb == "rm" {
			c.Say("Removed %s.", name)
			return nil
		}
		t, _ := f.Task(name)
		c.Set("task", t)
		c.Say("%s  %s  %d a day  %s", name, t.Kind, t.ADay, t.Timeout)
		for _, s := range redeploy {
			c.Say("%s gets LYNK_URL and LYNK_KEY on its next publish. Run lynk site publish %s.", s, s)
		}
		return nil
	}
}

func list(c *cli.Ctx) error {
	tasks := c.Node.Settings().Tasks()
	rows := [][]string{{"NAME", "KIND", "SITES", "A DAY", "TIMEOUT", "STATE"}}
	for i, item := range tasks {
		t := defaults(item)
		state := "ready"
		if t.Paused {
			state = "stopped"
		}
		rows = append(rows, []string{t.Name, t.Kind, strings.Join(t.Sites, ", "), fmt.Sprint(t.ADay), t.Timeout, state})
		t.Prompt, t.Shape = "", ""
		tasks[i] = t
	}
	c.Set("tasks", tasks)
	c.Table(rows)
	return nil
}

func show(c *cli.Ctx) error {
	name := c.Text("name")
	if err := settings.GoodName(name); err != nil {
		return err
	}
	if c.Has("--key") {
		return query(c, request{AppRequest: site.AppRequest{Get: true, Ask: site.Ask{Task: name, Key: c.Text("--key")}}}, true)
	}
	f := c.Node.Settings()
	t, err := f.Task(name)
	if err != nil {
		return err
	}
	t = defaults(t)
	c.Set("task", t)
	c.Say("%s  %s  %d a day  %s", t.Name, t.Kind, t.ADay, t.Timeout)
	if t.Paused {
		c.Say("Stopped")
	}
	if t.Project != "" {
		c.Say("Project  %s", t.Project)
	}
	if t.Model != "" {
		c.Say("Model  %s", t.Model)
	}
	c.Say("Sites  %s\n%s", strings.Join(t.Sites, ", "), t.Prompt)
	c.Say("Answer shape  %s", shape(t))
	looks, _ := c.Node.Looks(c)
	var recent, asks []store.TaskInfo
	if !looks[f.Network().Hub].Part("tasks", &recent) {
		c.Note("No report from the hub. Check lynk machine list.")
	}
	for _, a := range recent {
		if a.Task == name {
			asks = append(asks, a)
			c.Say("%s  %s  %s  %s", a.Key, a.By, a.Status, a.Link)
		}
	}
	c.Set("asks", asks)
	return nil
}

func ask(c *cli.Ctx) error {
	key := c.Text("--key")
	if !c.Has("--key") {
		key = store.NewID()
	}
	data, err := read(c, "--data")
	if err != nil {
		return err
	}
	q := site.Ask{Task: c.Text("name"), Say: c.Text("--say"), After: c.Text("--after"), Key: key}
	if len(q.Say) > maxSay {
		return errors.New("keep --say under 10 KB")
	}
	return query(c, request{AppRequest: site.AppRequest{Ask: q}, By: c.By, Data: data}, c.Has("--wait"))
}

func query(c *cli.Ctx, q request, wait bool) error {
	if err := settings.GoodName(q.Ask.Task); err != nil {
		return err
	}
	if !store.ValidWorkKey(q.Ask.Key) || q.Ask.After != "" && !store.ValidWorkKey(q.Ask.After) {
		return cli.Wrong{Text: "use 1 to 128 letters, digits or . _ / - for the key"}
	}
	var a result
	for {
		a = result{}
		if err := c.Node.JSON(c, c.Node.Settings().Network().Hub, "POST", "/task/ask", q, &a); err != nil {
			return fmt.Errorf("task key %s: %w", q.Ask.Key, err)
		}
		if !wait || q.Get && q.Wait == 0 || a.Status != "waiting" && a.Status != "running" {
			break
		}
		q = request{AppRequest: site.AppRequest{Get: true, Wait: 50, Ask: site.Ask{Task: q.Ask.Task, Key: q.Ask.Key}}}
	}
	c.Set("key", a.Key)
	c.Set("status", a.Status)
	c.Set("thread", a.Thread)
	c.Set("link", a.Link)
	if wait && len(a.Answer) > 0 {
		c.Set("answer", a.Answer)
		if !c.JSON {
			c.Say("%s", a.Answer)
		}
	} else {
		c.Say("%s  %s  %s", a.Key, a.Status, a.Link)
	}
	if a.Problem != "" {
		c.Set("problem", a.Problem)
		if a.Problem == store.ErrTaskLimit.Error() {
			c.Set("code", "daily_limit")
			c.Set("later", true)
		}
		c.Say("%s", a.Problem)
	}
	if a.Status == "failed" || a.Status == "unconfirmed" || a.Status == "question" {
		c.Attention()
	}
	return nil
}
