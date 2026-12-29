package work

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
)

func Commands() []cli.Command {
	key := cli.Word("key", "KEY", "1 to 128 letters, digits or . _ / -")
	return []cli.Command{
		{Noun: "work", Verb: "add", Summary: "give a task to an agent once", Args: []cli.Arg{
			key,
			cli.Option("--project", "NAME", "the project to work in").Must(),
			cli.Option("--prompt", "FILE|-", "read the task from a file or stdin. The starting machine keeps a private copy for retry").Must(),
			cli.Option("--base", "REF", "start at this commit, branch or tag. Normally HEAD. origin/BRANCH is fetched first"),
			cli.Option("--from", "KEY", "start at the commit this work left"),
			cli.Option("--model", "PROVIDER/MODEL", "use this agent model"),
			cli.Option("--on", "MACHINE", "start on this machine"),
			cli.Yes("--isolated", "use a separate repository without remotes or project setup"),
			cli.Option("--then", "HOOK", "tell this hook when the agent finishes"),
			cli.Option("--title", "TEXT", "the title of the T3 thread"),
		}, Run: command("add")},
		{Noun: "work", Verb: "list", Summary: "list work, newest first", Run: command("list")},
		{Noun: "work", Verb: "show", Summary: "show a task, its attempts and the commit it left", Args: []cli.Arg{key}, Run: command("show")},
		{Noun: "work", Verb: "retry", Summary: "give the task to another thread, even if the first one started", Args: []cli.Arg{key}, Run: command("retry")},
		{Noun: "work", Verb: "rm", Summary: "forget the task and remove its isolated repository with its threads", Args: []cli.Arg{key}, Run: command("rm")},
	}
}

func command(verb string) func(*cli.Ctx) error {
	return func(c *cli.Ctx) error {
		q := request{Key: c.Text("key"), Project: c.Text("--project"), Base: c.Text("--base"), From: c.Text("--from"), Model: c.Text("--model"), On: c.Text("--on"), Then: c.Text("--then"), Title: c.Text("--title"), By: c.By, Isolated: c.Has("--isolated")}
		if verb != "list" && !store.ValidWorkKey(q.Key) {
			return cli.Wrong{Text: "use 1 to 128 letters, digits or . _ / - for the key"}
		}
		if c.Has("--base") && c.Has("--from") {
			return cli.Wrong{Text: "use either --base or --from"}
		}
		if verb == "add" {
			var b []byte
			var err error
			if file := c.Text("--prompt"); file == "-" {
				b, err = io.ReadAll(c.In)
			} else {
				b, err = os.ReadFile(file)
			}
			if err != nil {
				return err
			}
			q.Prompt = string(b)
			if strings.TrimSpace(q.Prompt) == "" {
				return cli.Wrong{Text: "give a nonempty prompt"}
			}
		}
		if verb == "retry" {
			c.Note("The earlier thread may still be running. Retrying can leave two agents working on this task.")
		}
		var out answer
		name := c.Node.Settings().Network().Hub
		if err := c.Node.JSON(c, name, "POST", "/work/"+verb, q, &out); err != nil {
			var failed *node.Failed
			if !errors.As(err, &failed) {
				if node.Explain(err) != nil {
					return err
				}
				return cli.Fix("hub_away", fmt.Sprintf("the hub %s did not answer: %v", name, err), "lynk machine list", false)
			}
			if failed.Status == 429 {
				c.Say("%s", failed.Text)
				c.Set("error", failed.Text)
				for k, v := range node.Explain(err).Details() {
					c.Set(k, v)
				}
				c.Attention()
				return nil
			}
			return err
		}
		switch verb {
		case "list":
			c.Set("work", out.List)
			rows := [][]string{{"KEY", "PROJECT", "MACHINE", "STATUS", "ATTEMPT", "THREAD"}}
			for _, a := range out.List {
				rows = append(rows, []string{a.Key, a.Project, a.Machine, a.Status, fmt.Sprint(a.Attempt), a.Link})
			}
			c.Table(rows)
		case "rm":
			c.Set("key", q.Key)
			c.Say("Forgot %s.", q.Key)
		default:
			a := out.Work
			c.Set("work", a)
			c.Set("key", a.Key)
			c.Set("project", a.Project)
			c.Set("attempt", a.Attempt)
			c.Set("status", a.Status)
			c.Set("machine", a.Machine)
			c.Set("thread", a.Thread)
			c.Set("link", a.Link)
			c.Set("base", a.Base)
			c.Set("folder", a.Dir)
			c.Set("commit", a.Commit)
			if verb == "show" {
				c.Set("attempts", out.Attempts)
			} else {
				c.Set("created", out.Created)
			}
			c.Say("%s  %s  %s  attempt %d  %s", a.Key, a.Project, a.Machine, a.Attempt, a.Status)
			if a.Link != "" {
				c.Say("%s", a.Link)
			}
			if verb == "show" {
				c.Say("Base    %s", a.Base)
				if a.Dir != "" {
					c.Say("Folder  %s", a.Dir)
				}
				if a.Commit != "" {
					c.Say("Commit  %s", a.Commit)
				}
				for _, prior := range out.Attempts[1:] {
					c.Say("Attempt %d  %s  %s", prior.Attempt, prior.Status, prior.Link)
				}
			}
			if a.Problem != "" {
				c.Say("%s", a.Problem)
			}
			if out.Away {
				c.Set("away", true)
				c.Say("Could not check %s. Showing the last report.", a.Machine)
			}
			if a.Status == "unconfirmed" {
				c.Say("The start is unconfirmed. Check T3 Code before retrying.")
				c.Next("lynk work retry "+a.Key, "A retry may start a second agent.", true)
			}
		}
		return nil
	}
}
