package project

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/t3"
)

func Commands() []cli.Command {
	var out []cli.Command
	add := func(noun, verb, summary string, run func(*cli.Ctx) error, args ...cli.Arg) {
		out = append(out, cli.Command{Noun: noun, Verb: verb, Summary: summary, Run: run, On: true, Args: args})
	}
	dir := cli.Option("--dir", "DIR", "folder under home")
	add("project", "ready", "prepare keys, packages and a local database", ready, cli.Yes("--fresh", "repeat package setup"))
	add("project", "list", "show checkouts, edits and unpushed work", listProjects, cli.Yes("--here", "only this machine"))
	add("project", "show", "show project settings", showProject, cli.Name.Maybe())
	add("project", "sync", "bring repositories to every machine", syncProjects,
		cli.Yes("--dry-run", "only say what would happen"),
		cli.Yes("--here", "only this machine"))
	add("project", "add", "register and sync a Git repository", change("add"),
		cli.Word("repo", "REPO", "OWNER/REPO or Git address"),
		cli.Option("--name", "NAME", "project name"), dir, cli.Option("--only", "MACHINE", "use only these machines").Several(), cli.Option("--not-on", "MACHINE", "skip this machine").Several())
	add("project", "set", "change a project", change("set"),
		cli.Name, dir,
		cli.Option("--repo", "REPO", "Git address"),
		cli.Option("--setup", "COMMAND", "package setup").Several(),
		cli.Option("--only", "MACHINE", "use only these machines").Several(),
		cli.Option("--not-on", "MACHINE", "skip this machine").Several(),
		cli.Option("--env", "FILE", "share keys here").Several(),
		cli.Option("--file", "YAML", "replace settings from a file or - for standard input"))
	add("project", "rm", "forget a project and leave its files alone", change("rm"), cli.Name)
	file := cli.Option("--file", "FILE", "env file relative to the checkout")
	key := cli.Word("key", "KEY", "name or secret file path")
	add("env", "resolve", "choose a recovered value by number", envCommand("resolve"), key, file, cli.Count("--copy", "0 for the hub or a number from env list"))
	for _, a := range [][2]string{
		{"list", "show names and stale copies"},
		{"set", "read a new value from stdin"},
		{"share", "share local values"},
		{"take", "replace local edits with shared values"},
		{"keep", "keep values here and share their location"},
		{"local", "use a different value on each machine"},
		{"rm", "stop sharing and leave existing copies alone"},
		{"pull", "apply waiting values even while programs run"},
	} {
		args := []cli.Arg{file}
		switch a[0] {
		case "list", "pull":
		case "set":
			args = append(args, key)
		default:
			args = append(args, key.Several())
		}
		if a[0] == "share" {
			args = append(args, cli.Yes("--replace", "choose your edit after a conflict"))
		}
		add("env", a[0], a[1], envCommand(a[0]), args...)
	}
	add("db", "list", "show local database copies", dbCommand("list"))
	add("db", "add", "copy the project database", dbCommand("add"), cli.Name.Maybe(), cli.Count("--days", "days to keep a temporary copy"))
	add("db", "reset", "replace a copy from the latest clean template", dbCommand("reset"), cli.Name.Maybe())
	add("db", "start", "start the checkout database and its companion", dbCommand("start"))
	add("db", "rm", "remove a local copy", dbCommand("rm"), cli.Name.Maybe())
	add("db", "refresh", "refresh a clean template on this machine or a peer", dbCommand("refresh"),
		cli.Option("--from", "MACHINE", "source machine or production").Or("production"),
		cli.Option("--to", "MACHINE", "destination machine or auto"))
	add("server", "list", "show running and stopped servers", serverCommand("list"))
	for _, a := range [][2]string{
		{"show", "show a server"},
		{"logs", "read recent logs"},
		{"stop", "stop a server for up to two weeks"},
		{"start", "start a stopped server or build a project app"},
		{"rm", "forget a stopped server"},
	} {
		add("server", a[0], a[1], serverCommand(a[0]), cli.Name)
	}
	add("server", "move", "run a dev server with local edits on another machine", serverCommand("move"),
		cli.Name,
		cli.Word("machine", "MACHINE", "destination"),
		cli.Yes("--copy", "leave this one running"))
	out = append(out, cli.Command{Noun: "server", Verb: "record", Hidden: true, Run: filterLogs, Summary: "filter dev server logs"})
	return out
}

func showProject(c *cli.Ctx) error {
	name := c.Text("name")
	if name == "" {
		p, _, e := here(c, c.Node, c.Dir)
		if e != nil {
			return e
		}
		name = p.Name
	}
	p, e := Get(c.Node.Settings(), name)
	if e != nil {
		return e
	}
	c.Set("project", p)
	c.Say("%s\n%s", name, settings.Encode(p))
	return nil
}

func change(verb string) func(*cli.Ctx) error {
	return func(c *cli.Ctx) error {
		name := c.Text("name")
		repo := c.Text("repo")
		if verb == "add" {
			name = c.Text("--name")
			if !validRepo(repo) {
				return errors.New("use a Git address without credentials")
			}
			if name == "" {
				name = strings.ToLower(strings.TrimSuffix(filepath.Base(repo), ".git"))
			}
		}
		if e := settings.GoodName(name); e != nil {
			return e
		}
		var replacement Project
		if file := c.Text("--file"); file != "" {
			var b []byte
			var err error
			if file == "-" {
				b, err = io.ReadAll(c.In)
			} else {
				b, err = os.ReadFile(file)
			}
			if err != nil {
				return errors.New("cannot read project file")
			}
			if json.Valid(b) {
				decoder := json.NewDecoder(bytes.NewReader(b))
				decoder.DisallowUnknownFields()
				err = decoder.Decode(&replacement)
			} else {
				err = settings.Decode(string(b), &replacement)
			}
			if err != nil {
				return errors.New("cannot read project YAML or JSON")
			}
			replacement.Name = name
		}
		saved, e := c.Node.Save(c, c.By, verb+" project "+name, func(f settings.Files) (map[string]string, error) {
			p, e := Get(f, name)
			path := "projects/" + name + ".yaml"
			if verb == "add" {
				if e == nil {
					return nil, cli.Fix("already_exists", "project exists", "lynk project set "+name, false)
				}
				p = Project{Name: name, Repo: repo}
			} else if e != nil {
				return nil, e
			}
			if verb == "rm" {
				return map[string]string{path: ""}, nil
			}
			if replacement.Name != "" {
				p = replacement
			}
			if v := c.Text("--dir"); v != "" {
				if filepath.IsAbs(v) {
					v, _ = filepath.Rel(c.Node.Home, v)
				}
				p.Dir = v
			}
			if c.Has("--repo") {
				p.Repo = c.Text("--repo")
			}
			if c.Has("--setup") {
				p.Setup = c.All("--setup")
			}
			if c.Has("--only") {
				p.Only = c.All("--only")
			}
			if c.Has("--not-on") {
				p.Off = c.All("--not-on")
			}
			if c.Has("--env") {
				p.Env = c.All("--env")
			}
			return map[string]string{path: settings.Encode(p)}, nil
		})
		if e == nil && verb == "add" {
			c.Say("%s saved. Starting project sync.", name)
			p, _ := Get(saved, name)
			for _, m := range saved.Names("machines") {
				if !p.enabled(m) {
					continue
				}
				var msg string
				if err := c.Node.JSON(c, m, "POST", "/project/sync/"+name, nil, &msg); err != nil {
					msg = "Could not sync."
					c.Next("lynk project sync --on "+m, "When "+m+" is ready.", false)
					c.Attention()
				}
				c.Say("%s  %s", m, msg)
			}
		} else if e == nil {
			c.Say("%s saved. Local files are unchanged.", name)
		}
		return e
	}
}

func localProjects(ctx context.Context, n *node.Node) Projects {
	out := Projects{}
	eachProject(n, func(p Project) { out[p.Name] = checkout(ctx, n, p) })
	return out
}

func listProjects(c *cli.Ctx) error {
	all := map[string]Projects{c.Node.Name: localProjects(c, c.Node)}
	if !c.Has("--here") {
		looks, _ := c.Node.Looks(c)
		for _, m := range c.Node.Settings().Names("machines") {
			if m == c.Node.Name {
				continue
			}
			l, ok := looks[m]
			if !ok || l.Away {
				c.Say("%s is away", m)
			}
			var ps Projects
			if l.Part("projects", &ps) {
				all[m] = ps
			}
		}
	}
	c.Set("projects", all)
	rows := [][]string{{"Machine", "Project", "Branch", "Edits", "Ahead", "Behind", "Problem"}}
	for _, m := range slices.Sorted(maps.Keys(all)) {
		for _, name := range slices.Sorted(maps.Keys(all[m])) {
			p := all[m][name]
			rows = append(rows, []string{m, name, p.Branch, fmt.Sprint(p.Changed), fmt.Sprint(p.Ahead), fmt.Sprint(p.Behind), p.Problem})
		}
	}
	c.Table(rows)
	return nil
}

func syncProjects(c *cli.Ctx) error {
	dry := c.Has("--dry-run")
	all := map[string]map[string]string{}
	for _, m := range c.Node.Settings().Names("machines") {
		var changes map[string]string
		if m == c.Node.Name {
			changes = syncLocal(c, c.Node, dry)
			_ = c.Node.JSON(c, m, "POST", "/project/report", nil, nil) // without the daemon it comes later
		} else if c.Has("--here") {
			continue
		} else if e := c.Node.JSON(c, m, "POST", fmt.Sprintf("/project/sync?dry=%t", dry), nil, &changes); e != nil {
			c.Say("%s is away or could not sync", m)
			c.Attention()
			continue
		}
		all[m] = changes
		for _, p := range slices.Sorted(maps.Keys(changes)) {
			c.Say("%s %s  %s", m, p, changes[p])
			if strings.HasPrefix(changes[p], "failed:") {
				c.Attention()
			}
		}
	}
	c.Set("changes", all)
	return nil
}

func Start(d *node.Daemon) {
	t3.Register(d)
	registerVault(d)
	registerDB(d)
	registerServers(d)
	// Work placement needs a new checkout before the next minute's report.
	// Serialize both reports so an older scan can't hide a new checkout.
	var reports sync.Mutex
	report := func(ctx context.Context) error {
		reports.Lock()
		defer reports.Unlock()
		return d.Tell("projects", localProjects(ctx, d.Node))
	}
	d.Every("projects", time.Minute, report)
	d.Mux.HandleFunc("POST /project/report", func(w http.ResponseWriter, r *http.Request) { node.Reply(w, report(r.Context()) == nil) })
	d.Mux.HandleFunc("POST /project/sync/{name}", func(w http.ResponseWriter, r *http.Request) {
		f, err := d.Newest(r.Context())
		if err != nil {
			node.Reject(w, err, 503)
			return
		}
		p, err := Get(f, r.PathValue("name"))
		if err != nil || !p.enabled(d.Name) {
			http.NotFound(w, r)
			return
		}
		msg, err := syncOne(r.Context(), d.Node, p, false)
		if err != nil {
			node.Reject(w, err, 500)
			return
		}
		_ = report(r.Context())
		node.Reply(w, msg)
	})
	d.Mux.HandleFunc("POST /project/sync", func(w http.ResponseWriter, r *http.Request) {
		changes := syncLocal(r.Context(), d.Node, r.URL.Query().Get("dry") == "true")
		_ = report(r.Context())
		node.Reply(w, changes)
	})
	d.Every("project sync", time.Hour, func(ctx context.Context) error {
		for name, v := range syncLocal(ctx, d.Node, false) {
			if strings.HasPrefix(v, "failed:") {
				return fmt.Errorf("%s %s", name, v)
			}
		}
		return nil
	})
}

func install(ctx context.Context, n *node.Node, p Project, root string, fresh bool) error {
	locks := [][3]string{
		{"pnpm-lock.yaml", "node_modules", "pnpm install --frozen-lockfile"},
		{"yarn.lock", "node_modules", "yarn install --frozen-lockfile"},
		{"bun.lock", "node_modules", "bun install --frozen-lockfile"},
		{"bun.lockb", "node_modules", "bun install --frozen-lockfile"},
		{"package-lock.json", "node_modules", "npm ci"},
		{"uv.lock", ".venv", "uv sync --frozen"},
		{"poetry.lock", "", "poetry install"},
		{"go.sum", "", "go mod download"},
		{"Cargo.lock", "", "cargo fetch --locked"},
		{"Gemfile.lock", "", "bundle install"},
		{"composer.lock", "vendor", "composer install"},
		{"Podfile.lock", "Pods", "pod install --deployment"},
	}
	var fingerprint, steps []string
	seen := map[string]bool{}
	for _, l := range locks {
		b, e := os.ReadFile(filepath.Join(root, l[0]))
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return e
		}
		fingerprint = append(fingerprint, l[0], digest(b))
		if l[1] != "" && seen[l[1]] {
			continue
		}
		seen[l[1]] = true
		steps = append(steps, l[2])
		if len(p.Setup) == 0 && l[1] != "" {
			if _, e = os.Stat(filepath.Join(root, l[1])); e != nil {
				fresh = true
			}
		}
	}
	if len(p.Setup) > 0 {
		steps = p.Setup
	}
	if len(steps) == 0 {
		return nil
	}
	stamp := n.State("ready", digest([]byte(root)))
	want := digest([]byte(strings.Join(append(fingerprint, steps...), "\x00")))
	if b, _ := os.ReadFile(stamp); !fresh && string(b) == want {
		return nil
	}
	for i, step := range steps {
		cmd := exec.CommandContext(ctx, "sh", "-ec", "umask 022\n"+step)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CI=1")
		if e := diagnostics(ctx, p, root).run(cmd, fmt.Errorf("package setup step %d failed in %s", i+1, root)); e != nil {
			return e
		}
	}
	return node.WriteFile(stamp, []byte(want))
}
