// Package posthog asks a PostHog project questions and says what it answered. It has no opinion about the numbers.
package posthog

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
)

func init() {
	settings.Check("posthog", func(f settings.Files, name string) error {
		p, e := f.PostHog(name)
		if e != nil {
			return e
		}
		return check(p)
	})
}

func check(p settings.PostHog) error {
	if p.Project <= 0 {
		return errors.New("use a positive PostHog project ID")
	}
	u, e := url.Parse(p.Host)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.Path != "" && u.Path != "/" || strings.ContainsAny(p.Host, "?#%") || strings.HasSuffix(u.Host, ":") {
		return errors.New("use an HTTPS host without a path, login, query or fragment")
	}
	if u.Port() != "" {
		if port, e := strconv.ParseUint(u.Port(), 10, 16); e != nil || port == 0 {
			return errors.New("use an HTTPS port between 1 and 65535")
		}
	}
	return nil
}

func Commands() []cli.Command {
	id := cli.Count("--id", "PostHog project number")
	key := cli.Option("--key-file", "FILE|-", "read a personal API key from a file or standard input")
	region := cli.Option("--region", "", "PostHog Cloud region (default us)").Among("us", "eu")
	host := cli.Option("--host", "URL", "your own HTTPS host instead of a region")
	return []cli.Command{
		{Noun: "posthog", Verb: "add", Summary: "connect a PostHog project", Args: []cli.Arg{cli.Name, id.Must(), region, host, key.Must()}, Run: change("add")},
		{Noun: "posthog", Verb: "set", Summary: "change a PostHog project or replace its key", Args: []cli.Arg{cli.Name, id, region, host, key}, Run: change("set")},
		{Noun: "posthog", Verb: "list", Summary: "list connected PostHog projects", Run: list},
		{Noun: "posthog", Verb: "show", Summary: "show a project and check query access", Args: []cli.Arg{cli.Name}, Run: show},
		{Noun: "posthog", Verb: "rm", Summary: "forget a PostHog project and its saved key", Args: []cli.Arg{cli.Name}, Run: remove},
		{Noun: "posthog", Verb: "query", Summary: "run an endpoint or a HogQL query", Run: query, Args: []cli.Arg{
			cli.Name, cli.Word("endpoint", "ENDPOINT", "the name in PostHog").Maybe(),
			cli.Option("--var", "NAME=VALUE", "set an endpoint variable. 7 and true are typed, '\"7\"' is text").Several(),
			cli.Option("--sql", "FILE|-", "read HogQL from a file or standard input"),
			cli.Yes("--fresh", "skip cached results, but not a stored (materialized) one"),
		}},
	}
}

func input(c *cli.Ctx, flag string, limit int64) ([]byte, error) {
	r := c.In
	if path := c.Text(flag); path != "-" {
		f, e := os.Open(path)
		if e != nil {
			return nil, fmt.Errorf("cannot open %s. Check the path and permissions", flag)
		}
		defer f.Close()
		r = f
	}
	if r != nil {
		b, e := io.ReadAll(io.LimitReader(r, limit+1))
		if e == nil && int64(len(b)) <= limit && len(bytes.TrimSpace(b)) > 0 {
			return b, nil
		}
	}
	return nil, fmt.Errorf("check %s. Give it between 1 and %d bytes", flag, limit)
}

var bearer = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)

func change(verb string) func(*cli.Ctx) error {
	return func(c *cli.Ctx) error {
		name := c.Text("name")
		if e := settings.GoodName(name); e != nil {
			return cli.Wrong{Text: e.Error()}
		}
		if c.Has("--region") && c.Has("--host") {
			return cli.Wrong{Text: "choose either --region or --host"}
		}
		if verb == "set" && !c.Has("--id") && !c.Has("--region") && !c.Has("--host") && !c.Has("--key-file") {
			return cli.Wrong{Text: "give a project ID, region, host or key file to change"}
		}
		var key []byte
		if c.Has("--key-file") {
			b, e := input(c, "--key-file", 8192)
			if e != nil {
				return e
			}
			key = bytes.TrimSpace(b)
			if !bearer.Match(key) {
				return errors.New("give --key-file a single PostHog API key")
			}
		}
		path := "posthog/" + name
		var p settings.PostHog
		_, e := c.Node.Save(c, c.By, verb+" "+path, func(f settings.Files) (map[string]string, error) {
			current, e := f.PostHog(name)
			if verb == "add" {
				if e == nil {
					return nil, cli.Fix("already_exists", name+" exists", "lynk posthog set "+name, false)
				}
				if !errors.Is(e, settings.ErrNone) {
					return nil, e
				}
				current.Host = "https://us.posthog.com"
			} else if e != nil {
				return nil, e
			}
			p = current
			if c.Has("--id") {
				p.Project = c.Int("--id")
			}
			if c.Has("--host") {
				p.Host = strings.TrimSuffix(c.Text("--host"), "/")
			}
			if c.Has("--region") {
				p.Host = "https://" + c.Text("--region") + ".posthog.com"
			}
			if e := check(p); e != nil {
				return nil, cli.Wrong{Text: e.Error()}
			}
			if verb == "set" && p == current {
				return nil, nil
			}
			return map[string]string{path + ".yaml": settings.Encode(p)}, nil
		})
		if e != nil {
			return e
		}
		if key != nil {
			if e := project.SaveSecret(c, c.Node, path, key); e != nil {
				return cli.Fix("posthog_key", fmt.Sprintf("could not save the key (%v)", e), "lynk posthog set "+name+" --key-file -", true)
			}
		}
		c.Set("project", p)
		c.Say("Saved %s.", name)
		c.Next("lynk posthog show "+name, "Check access.", false)
		return nil
	}
}

// Removing the key is a side effect. Do it once, outside a retried settings edit.
func remove(c *cli.Ctx) error {
	name := c.Text("name")
	if e := settings.GoodName(name); e != nil {
		return cli.Wrong{Text: e.Error()}
	}
	f, e := c.Node.Newest(c)
	if e != nil {
		return e
	}
	if _, e := f.PostHog(name); e != nil {
		return e
	}
	path := "posthog/" + name
	if e := project.DropSecret(c, c.Node, path); e != nil {
		return e
	}
	_, e = c.Node.SaveFrom(c, settings.Change{Base: f.Rev, By: c.By, Why: "Remove " + path, Files: map[string]string{path + ".yaml": ""}})
	if e != nil {
		return cli.Fix("posthog_key", fmt.Sprintf("the key was removed. Check before retrying (%v)", e), "lynk posthog list", false)
	}
	c.Say("Removed %s and its saved key from LYNK.", name)
	return nil
}

func list(c *cli.Ctx) error {
	f := c.Node.Settings()
	projects := []settings.PostHog{}
	rows := [][]string{{"NAME", "ID", "HOST"}}
	for _, name := range f.Names("posthog") {
		p, e := f.PostHog(name)
		if e != nil {
			return e
		}
		if e := check(p); e != nil {
			return e
		}
		projects = append(projects, p)
		rows = append(rows, []string{name, strconv.Itoa(p.Project), p.Host})
	}
	c.Set("projects", projects)
	c.Table(rows)
	return nil
}

func show(c *cli.Ctx) error {
	p, e := c.Node.Settings().PostHog(c.Text("name"))
	if e != nil {
		return e
	}
	if _, e := run(c, p, "query/", hogQL("SELECT 1", false)); e != nil {
		return e
	}
	c.Set("project", p)
	c.Say("%s  %d  %s  query access works", p.Name, p.Project, p.Host)
	return nil
}
