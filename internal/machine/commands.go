package machine

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/service"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/t3"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

func readJSON(path string, v any) bool {
	b, e := os.ReadFile(path)
	return e == nil && json.Unmarshal(b, v) == nil
}
func outPaths(f settings.Files) []string { return slices.Sorted(maps.Keys(f.Data)) }
func Commands() []cli.Command {
	initArgs := []cli.Arg{cli.Option("--name", "NAME", "machine name, normally its Tailscale name"), cli.Yes("--always-on", "this machine stays on"), cli.Yes("--yes", "set up without prompting")}
	return []cli.Command{
		{Noun: "machine", Verb: "setup", Summary: "start a network or resume setup", Early: true, Args: initArgs, Run: setup},
		{Noun: "machine", Verb: "join", Summary: "join through the hub's Tailscale name", Early: true, Args: append([]cli.Arg{cli.Word("hub", "HUB", ""), cli.Yes("--replace", "archive the old network and join this one")}, initArgs...), Run: setup},
		{Noun: "machine", Verb: "list", Summary: "see the machines and available space", Run: list},
		{Noun: "machine", Verb: "show", Summary: "see facts, group decisions and problems", Args: []cli.Arg{cli.Name.Maybe()}, Run: show},
		{Noun: "machine", Verb: "set", Summary: "change what a machine is used for", Args: []cli.Arg{cli.Name, cli.Option("--address", "ADDRESS", "tailnet address"), cli.Option("--always-on", "", "stays awake").Among("yes", "no", "true", "false", "on", "off"), cli.Option("--about", "TEXT", "note for agents"), cli.Option("--group", "GROUP=MODE", "auto, allow, prefer or deny").Several(), cli.Option("--watch", "NAME=PATTERN,...", "watched services, empty to remove").Several(), cli.Option("--watch-project", "NAME=PROJECT", "where an agent repairs them").Several(), cli.Option("--watch-report", "NAME=COMMAND", "prints what is wrong as JSON").Several(), cli.Option("--watch-protect", "NAME=yes", "never stop these from LYNK").Several(), cli.Option("--check", "MARK=HOURS", "backup age, empty to remove").Several(), cli.Option("--label", "NAME=REGEXP", "process group, empty to remove").Several(), cli.Option("--all-images", "", "clean all unused Docker images").Among("yes", "no"), cli.Option("--keep", "ITEM", "what cleaning leaves alone: all, servers, databases, docker, images, go, pnpm, uv, xcrun, xcode or a path. Empty clears the list").Several()}, Run: set},
		{Noun: "machine", Verb: "doctor", Early: true, Summary: "check this network and how to repair it", Args: []cli.Arg{cli.Name.Maybe(), cli.Yes("--fix", "repair safe problems")}, Run: doctor},
		{Noun: "machine", Verb: "clean", Summary: "remove unused generated files", On: true, Args: []cli.Arg{cli.Yes("--dry-run", "show what would go")}, Run: clean},
		{Noun: "machine", Verb: "rm", Summary: "forget a machine and leave its files", Args: []cli.Arg{cli.Name}, Run: remove},
		{Noun: "machine", Verb: "watch", Summary: "inspect or retry a watched service", On: true, Args: []cli.Arg{cli.Word("action", "", "").Among("logs", "run", "fix", "hide", "unhide"), cli.Name}, Run: watchCommand},
		{Noun: "admin", Verb: "agents", Summary: "install instructions, skills and extensions", Args: []cli.Arg{cli.Yes("--check", "only check"), cli.Yes("--replace", "save existing instruction files and replace them")}, Run: func(c *cli.Ctx) error {
			if e := agents(c, c.Node, c.Has("--check"), c.Has("--replace")); e != nil {
				c.Attention()
				c.Say("%s", e)
				if c.Has("--check") {
					c.Next("lynk admin agents", "Update the instructions.", false)
				} else if !c.Has("--replace") && strings.Contains(e.Error(), "left your ") {
					c.Next("lynk admin agents --replace", "Save existing instructions and replace them.", true)
				}
				return nil
			}
			c.Say("Agent instructions and skills are up to date.")
			return nil
		}},
		{Noun: "admin", Verb: "settings", Summary: "print settings, replace a file from standard input or remove one", Args: []cli.Arg{cli.Word("file", "FILE", "").Maybe(), cli.Yes("--write", "read replacement from standard input"), cli.Yes("--rm", "remove this file")}, Run: config},
		{Noun: "admin", Verb: "history", Summary: "show settings changes", Args: []cli.Arg{cli.Word("file", "FILE", "").Maybe()}, Run: history},
		{Noun: "admin", Verb: "undo", Summary: "reverse one settings change", Args: []cli.Arg{cli.Word("rev", "REV", "")}, Run: undo},
		{Noun: "admin", Verb: "hub", Summary: "move the hub to a reachable machine", Args: []cli.Arg{cli.Name}, Run: moveHub},
		{Noun: "admin", Verb: "update", Summary: "install a signed release", Args: []cli.Arg{cli.Yes("--check", "only check for a release"), cli.Yes("--back", "restore the previous program"), cli.Yes("--all", "on all machines")}, Run: update},
		{Noun: "admin", Verb: "update-worker", Hidden: true, Args: []cli.Arg{cli.Word("id", "ID", ""), cli.Yes("--back", "restore previous build")}, Run: updateWorker},
		{Noun: "admin", Verb: "uninstall", Summary: "remove LYNK services, links and program and keep data", Args: []cli.Arg{cli.Yes("--force", "also on a hub with other machines, or when T3 does not answer")}, Run: uninstall},
	}
}
func list(c *cli.Ctx) error {
	n := c.Node
	looks, e := n.Looks(c)
	if e != nil {
		return e
	}
	var problem string
	looks[n.Settings().Network().Hub].Part("move_problem", &problem)
	if n.IsHub() {
		problem = n.MoveProblem()
	}
	if problem != "" {
		c.Set("move_problem", problem)
		c.Say("%s", problem)
		if c.JSON {
			c.Next("lynk admin recover --force", "Only on the old hub, if the new one is lost.", true)
		}
		c.Attention()
	}
	PrintList(c, looks)
	return nil
}

// PrintList prints the machines from the same reports used for admin status.
func PrintList(c *cli.Ctx, looks map[string]node.Look) {
	n := c.Node
	c.Set("looks", looks)
	c.Set("machines", n.Settings().Machines())
	c.Set("hub", n.Settings().Network().Hub)
	c.Say("Hub %s · here %s · settings %.10s", n.Settings().Network().Hub, n.Name, n.Settings().Rev)
	rows := [][]string{{"MACHINE", "STATE", "VERSION", "MEM FREE", "DISK FREE", "ABOUT"}}
	for _, m := range n.Settings().Machines() {
		l, ok := looks[m.Name]
		var f Facts
		state := "online"
		if !ok || l.Away {
			state = "away"
		}
		mem, d := "—", "—"
		if l.Part("machine", &f) {
			mem = fmt.Sprintf("%.1f GB", float64(f.MemFree)/1e9)
			d = fmt.Sprintf("%.1f GB", float64(f.DiskFree)/1e9)
		}
		rows = append(rows, []string{m.Name, state, l.Version, mem, d, m.About})
	}
	c.Table(rows)
}
func show(c *cli.Ctx) error {
	name := c.Text("name")
	if name == "" {
		name = c.Node.Name
	}
	m, e := c.Node.Find(name)
	if e != nil {
		return e
	}
	looks, e := c.Node.Looks(c)
	if e != nil {
		return e
	}
	l, ok := looks[name]
	if !ok || l.Away {
		c.Say("%s is away. Showing what was last reported.", name)
	}
	var f Facts
	c.Set("machine", m)
	c.Set("look", l)
	c.Say("%s · %s · %s", name, m.Host, m.About)
	if l.Part("machine", &f) {
		c.Set("facts", f)
		if f.Processor != "" {
			c.Say("%s · %s", f.Processor, f.Model)
		}
		if f.LidClosed {
			c.Say("Lid closed")
		}
		c.Say("%s %s · %d cores · %.0f%% busy · %.1f GB memory and %.1f GB disk free", f.System, f.Arch, f.Cores, f.Busy*100, float64(f.MemFree)/1e9, float64(f.DiskFree)/1e9)
		for _, k := range settings.Groups {
			a := f.Groups[k]
			c.Say("%s (%s) %s", k, a.Set, a.Why)
		}
		for _, p := range f.Problems {
			c.Say("%s — %s", p.What, p.Do)
		}
		for _, k := range slices.Sorted(maps.Keys(f.Tools)) {
			t := f.Tools[k]
			c.Say("%s %s%s", k, t.Version, t.Why)
		}
	}
	var groups []Watched
	if l.Part("watched", &groups) {
		c.Set("watched", groups)
		for _, w := range groups {
			c.Say("%s · %d of %d services running", w.Name, w.Running, w.Count)
			for _, d := range w.Down {
				c.Say("  %s — %s, since %s", d.Name, d.What, d.Since.Local().Format("2 January 15:04"))
			}
		}
	}
	return nil
}
func set(c *cli.Ctx) error {
	name := c.Text("name")
	f, e := c.Node.Save(c, c.By, "Set "+name, func(f settings.Files) (map[string]string, error) {
		m, e := f.Machine(name)
		if e != nil {
			return nil, e
		}
		if c.Has("--address") {
			if strings.ContainsAny(c.Text("--address"), "/@?# ") || c.Text("--address") == "" {
				return nil, errors.New("give a tailnet address")
			}
			m.Address = c.Text("--address")
		}
		if c.Has("--always-on") {
			m.AlwaysOn = slices.Contains([]string{"yes", "true", "on"}, c.Text("--always-on"))
		}
		if c.Has("--about") {
			m.About = c.Text("--about")
		}
		if c.Has("--all-images") {
			m.AllImages = c.Text("--all-images") == "yes"
		}
		if c.Has("--keep") {
			m.Keep = slices.DeleteFunc(slices.Clone(c.All("--keep")), func(s string) bool { return s == "" })
			for _, k := range m.Keep {
				if !validKeep(k) {
					return nil, fmt.Errorf("unknown --keep %q. Use servers, databases, docker, images, go, pnpm, uv, xcode, xcrun or a path such as ./build", k)
				}
			}
		}
		for _, opt := range []string{"--watch", "--watch-project", "--watch-report", "--watch-protect", "--group", "--label", "--check"} {
			for _, raw := range c.All(opt) {
				k, v, ok := strings.Cut(raw, "=")
				if !ok || k == "" {
					return nil, fmt.Errorf("%s needs NAME=VALUE", opt)
				}
				switch opt {
				case "--watch", "--watch-project", "--watch-report", "--watch-protect":
					if e := setWatch(&m, opt, k, v); e != nil {
						return nil, e
					}
				case "--group":
					if m.Groups == nil {
						m.Groups = map[string]string{}
					}
					m.Groups[k] = v
				case "--label":
					if m.Labels == nil {
						m.Labels = map[string]string{}
					}
					if v == "" {
						delete(m.Labels, k)
						continue
					}
					if _, e := regexp.Compile(v); e != nil {
						return nil, e
					}
					m.Labels[k] = v
				case "--check":
					if m.Checks == nil {
						m.Checks = map[string]int{}
					}
					if v == "" {
						delete(m.Checks, k)
						continue
					}
					h, e := strconv.Atoi(v)
					if e != nil || h < 1 || !filepath.IsLocal(k) {
						return nil, errors.New("give a backup mark and positive hours")
					}
					m.Checks[k] = h
				}
			}
		}
		return map[string]string{"machines/" + name + ".yaml": settings.Encode(m)}, nil
	})
	if e != nil {
		return e
	}
	m, _ := f.Machine(name)
	c.Set("machine", m)
	c.Say("Saved %s", name)
	return nil
}
func remove(c *cli.Ctx) error {
	name := c.Text("name")
	looks, _ := c.Node.Looks(c)
	l, ok := looks[name]
	var servers struct{ Running []struct{ Name string } }
	l.Part("servers", &servers)
	if !ok || l.Away {
		c.Say("%s is away. Running programs may have changed.", name)
	}
	for _, s := range servers.Running {
		c.Say("Still running here on last report — %s", s.Name)
	}
	_, e := c.Node.Save(c, c.By, "Forget "+name, func(f settings.Files) (map[string]string, error) {
		if _, e := f.Machine(name); e != nil {
			return nil, e
		}
		var jobs []string
		if f.Network().Hub == name || f.Network().Gateway == name {
			jobs = append(jobs, "the hub or public gateway")
		}
		if funnel := f.Network().Funnel; funnel != nil && funnel.On == name {
			jobs = append(jobs, "the Funnel for public hooks")
		}
		for _, k := range []string{"crons", "sites", "hooks"} {
			for _, id := range f.Names(k) {
				var v map[string]any
				if e := f.Read(k, id, &v); e != nil {
					return nil, e
				}
				if v["on"] == name {
					jobs = append(jobs, k+"/"+id)
				}
			}
		}
		if len(jobs) > 0 {
			hint := ""
			if !ok || l.Away {
				hint = ". " + name + " is away, so add --gone to those commands"
			}
			return nil, fmt.Errorf("move or remove these first: %s%s", strings.Join(jobs, ", "), hint)
		}
		files := map[string]string{"machines/" + name + ".yaml": ""}
		net := f.Network()
		if net.Backup == name {
			net.Backup = ""
			files["network.yaml"] = settings.Encode(net)
		}
		return files, nil
	})
	if e == nil {
		c.Say("Forgot %s. Its files, services and keys stay there. Run lynk admin uninstall there to stop LYNK.", name)
	}
	return e
}
func uninstall(c *cli.Ctx) error {
	n := c.Node
	h, _ := os.UserHomeDir()
	if h != n.Home {
		return errors.New("run uninstall from the owning account")
	}
	if n.IsHub() && len(n.Settings().Machines()) > 1 && !c.Has("--force") {
		return cli.Fix("move_hub", "move the hub first. Forcing removal leaves other machines without a hub", "lynk admin uninstall --force", true)
	}
	p := filepath.Join(h, ".local/bin/lynk")
	if node.Program() == p {
		lock, err := lockProgram(p)
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	for _, name := range []string{"lynk", "lynk-gateway", "lynk-tunnel"} {
		if e := service.Remove(c, name); e != nil {
			return e
		}
	}
	if e := t3.ClearSetup(c, n); e != nil && !c.Has("--force") {
		return cli.Fix("t3_off", fmt.Sprintf("start T3 and repeat uninstall to clear its project setup, or go on without it: %v", e), "lynk admin uninstall --force", true)
	}
	var links map[string]string
	readJSON(n.Data("agent-links.json"), &links)
	if e := unlink(links, nil); e != nil {
		return e
	}
	if e := restoreAgents(n); e != nil {
		return e
	}
	if node.Program() == p {
		for _, kind := range []string{".previous", ".older", ""} { // the first two are for going back after an update
			if e := os.Remove(p + kind); e != nil && !os.IsNotExist(e) {
				return e
			}
		}
	}
	c.Say("Removed LYNK services and links. Site containers and project folders stay. Use Docker Compose down for each site and remove project folders only after saving your work. Keep or remove %s, %s and %s after backing up your keys and data.", n.Config(), n.Data(), n.State())
	return nil
}
