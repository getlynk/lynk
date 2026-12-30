package machine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/service"
	"github.com/getlynk/lynk/internal/settings"
)

// ProjectFolder is set by the program, because projects need machines the other way round.
var ProjectFolder func(*node.Node, string) (string, error)

// Watched is a group of services that LYNK looks after without having made them.
type Watched struct {
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	Hidden  bool   `json:"hidden,omitempty"` // a person knows all of it already
	Running int    `json:"running"`
	Count   int    `json:"count"`
	Down    []Down `json:"down,omitempty"`
}

// Down is one thing that is wrong: a service that failed, or a line from the project's own report.
type Down struct {
	Name    string    `json:"name"`
	What    string    `json:"what"`
	Detail  string    `json:"detail,omitempty"`
	Since   time.Time `json:"since"`
	Service bool      `json:"service,omitempty"`
}

func (d Down) key() string {
	if d.Service {
		return d.Name
	}
	return "report/" + d.Name
}

// watching is what a group remembers between two looks, and after a restart.
type watching struct {
	Since    map[string]time.Time
	Told     []string  // named in the last message
	At       time.Time // of the last message
	Reported []Down
	Asked    time.Time // when the project was asked last
}

// services says how a group is now. A service that starts, or runs for less than five minutes, may still fail: it is unclear,
// and keeps the state it had.
func services(ctx context.Context, group settings.Watch) (down []Down, unclear map[string]bool, running, count int, e error) {
	states, e := service.Match(ctx, group.Services)
	unclear = map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(states)) {
		s := states[name]
		if s.Running {
			running++
		}
		switch {
		case s.Failed:
			down = append(down, Down{Name: name, What: s.Why, Service: true})
		case s.Unclear, s.Running && !s.Since.IsZero() && time.Since(s.Since) < 5*time.Minute:
			unclear[name] = true
		}
	}
	return down, unclear, running, len(states), e
}

// report asks the project itself what is wrong. Its command prints a JSON list of {"name", "what", "detail", "since"}.
func report(ctx context.Context, n *node.Node, group settings.Watch) ([]Down, error) {
	dir := n.Home
	if group.Project != "" && ProjectFolder != nil {
		var e error
		if dir, e = ProjectFolder(n, group.Project); e != nil {
			return nil, e
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", group.Report)
	cmd.Dir, cmd.Env = dir, n.Env()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	if e := cmd.Run(); e != nil {
		return nil, e
	}
	var list []Down
	if e := json.Unmarshal(out.Bytes(), &list); e != nil {
		return nil, errors.New("it printed no JSON list")
	}
	for i := range list {
		if list[i].Name == "" || list[i].What == "" {
			return nil, errors.New("an entry has no name or what")
		}
		list[i].Service = false
		list[i].What, list[i].Detail = notify.Redact(list[i].What), notify.Redact(list[i].Detail)
	}
	return list, nil
}

// hidden is what a person asked not to hear about, for each group. It ends when the thing recovers.
func hidden(n *node.Node) map[string][]string {
	out := map[string][]string{}
	readJSON(n.State("watched-hidden.json"), &out)
	return out
}

const reportEvery = 10 * time.Minute

// watched looks at every group. With ask, a project is asked for its report even if that was done lately.
func watched(ctx context.Context, n *node.Node, memory map[string]watching, ask bool) ([]Watched, error) {
	var out []Watched
	quiet := hidden(n)
	groups := n.Me().Watch
	maps.DeleteFunc(memory, func(name string, _ watching) bool { _, ok := groups[name]; return !ok })
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		group, now := groups[name], time.Now()
		down, unclear, running, count, e := services(ctx, group)
		if e != nil {
			return out, e
		}
		m := memory[name]
		if group.Report == "" {
			m.Reported = nil
		} else if ask || now.Sub(m.Asked) >= reportEvery {
			m.Asked = now
			if list, e := report(ctx, n, group); e == nil {
				m.Reported = list
			} else { // what it said before still counts
				broken := Down{Name: "report", What: "The report of this group did not work", Detail: e.Error()}
				m.Reported = append(slices.DeleteFunc(slices.Clone(m.Reported), func(d Down) bool { return d.Name == broken.Name }), broken)
			}
		}
		down = append(down, m.Reported...)
		since := map[string]time.Time{}
		for i, d := range down {
			at, known := m.Since[d.key()]
			if !known {
				at = now
			}
			since[d.key()] = at
			if d.Since.IsZero() {
				down[i].Since = at
			}
		}
		for name := range unclear {
			if at, known := m.Since[name]; known {
				since[name] = at
				down = append(down, Down{Name: name, What: "starting again after a failure", Since: at, Service: true})
			}
		}
		m.Since = since
		memory[name] = m
		known := len(down) > 0 && !slices.ContainsFunc(down, func(d Down) bool { return !slices.Contains(quiet[name], d.key()) })
		out = append(out, Watched{Name: name, OK: len(down) == 0, Hidden: known, Running: running, Count: count, Down: down})
	}
	return out, nil
}

// tell decides about a message. Only what lasts for over an hour counts, and one message a day names all of it: a job that
// fails every few minutes, or in turn with others, would not leave the phone alone otherwise.
func (m *watching) tell(now time.Time, quiet []string) (news, solved bool) {
	var long []string
	for _, k := range slices.Sorted(maps.Keys(m.Since)) {
		if now.Sub(m.Since[k]) > time.Hour && !slices.Contains(quiet, k) {
			long = append(long, k)
		}
	}
	if len(m.Told) > 0 && !slices.ContainsFunc(m.Told, func(k string) bool { return slices.Contains(long, k) }) {
		m.Told, solved = nil, true
	}
	if slices.ContainsFunc(long, func(k string) bool { return !slices.Contains(m.Told, k) }) && now.Sub(m.At) > 24*time.Hour {
		m.Told, m.At, news = long, now, true
	}
	return news, solved
}

func watchGroups(ctx context.Context, d *node.Daemon) error {
	path := d.State("watched.json")
	memory := map[string]watching{}
	readJSON(path, &memory)
	list, e := watched(ctx, d.Node, memory, false)
	if e != nil {
		return e
	}
	quiet := hidden(d.Node)
	for _, w := range list {
		m := memory[w.Name]
		previous := len(m.Told) > 0
		news, solved := m.tell(time.Now(), quiet[w.Name])
		if still := slices.DeleteFunc(slices.Clone(quiet[w.Name]), func(k string) bool { return m.Since[k].IsZero() }); len(still) < len(quiet[w.Name]) {
			quiet[w.Name] = still
			e = errors.Join(e, node.WriteJSON(d.State("watched-hidden.json"), quiet))
		}
		memory[w.Name] = m
		t := trouble(d.Node, w, "tell")
		if w.OK || solved || news && previous {
			e = errors.Join(e, notify.Solved(ctx, d.Node, t.Key))
		}
		if news {
			e = errors.Join(e, notify.Report(ctx, d.Node, t))
		}
	}
	return errors.Join(e, node.WriteJSON(path, memory), d.Tell("watched", list))
}

func trouble(n *node.Node, w Watched, action string) notify.Trouble {
	var names, lines []string
	reported := 0
	for _, d := range w.Down {
		line := d.Name + ": " + d.What
		if d.Detail != "" {
			line += ". " + d.Detail
		}
		if d.Service {
			names = append(names, strings.TrimSuffix(d.Name, ".service"))
			line += fmt.Sprintf(" (lynk machine watch logs %s --on %s)", strings.TrimSuffix(d.Name, ".service"), n.Name)
		} else {
			reported++
		}
		lines = append(lines, line)
	}
	text := strings.Join(lines, "\n")
	if action == "tell" { // short enough for a phone
		var parts []string
		if len(names) > 0 {
			parts = append(parts, "Down: "+strings.Join(names, ", "))
		}
		if reported > 0 {
			parts = append(parts, fmt.Sprintf("%d reported by the project", reported))
		}
		text = strings.Join(parts, "\n")
	}
	var dir string
	if project := n.Me().Watch[w.Name].Project; project != "" && ProjectFolder != nil {
		if path, err := ProjectFolder(n, project); err == nil {
			dir = path
		}
	}
	return notify.Trouble{Key: "watch/" + n.Name + "/" + w.Name, Title: w.Name + " needs attention on " + n.Name, Project: dir, Log: text, Do: action}
}

func watchCommand(c *cli.Ctx) error {
	n, name := c.Node, c.Text("name")
	action := c.Text("action")
	if action == "hide" || action == "unhide" {
		if _, ok := n.Me().Watch[name]; !ok {
			return errors.New("that group is not watched here")
		}
		memory := map[string]watching{}
		readJSON(n.State("watched.json"), &memory)
		quiet := hidden(n)
		if delete(quiet, name); action == "hide" {
			quiet[name] = slices.Sorted(maps.Keys(memory[name].Since))
		}
		if e := node.WriteJSON(n.State("watched-hidden.json"), quiet); e != nil {
			return e
		}
		if action == "hide" {
			c.Say("%s stays quiet until something else fails", name)
		} else {
			c.Say("%s shows again", name)
		}
		return nil
	}
	if group, ok := n.Me().Watch[name]; ok && action == "fix" {
		memory := map[string]watching{}
		readJSON(n.State("watched.json"), &memory)
		groups, e := watched(c, n, memory, group.Report != "")
		if e != nil {
			return e
		}
		for _, w := range groups {
			if w.Name == name && !w.OK {
				return notify.FixCommand(c, trouble(n, w, "fix"))
			}
		}
		return errors.New("nothing is failing")
	}
	var patterns []string
	for _, group := range n.Me().Watch {
		patterns = append(patterns, group.Services...)
	}
	states, e := service.Match(c, patterns)
	if e != nil {
		return e
	}
	for id, s := range states {
		if id != name && strings.TrimSuffix(id, ".service") != name {
			continue
		}
		switch action {
		case "logs":
			v, e := service.Logs(c, id, 80)
			if e != nil {
				return e
			}
			c.Say("%s", notify.Redact(v))
			return nil
		case "run":
			if !s.Failed {
				return errors.New("this service is not failing")
			}
			if e := service.Start(c, id); e != nil {
				return e
			}
			now, e := service.Look(c, id)
			if e != nil {
				return e
			}
			if now.Failed {
				return fmt.Errorf("service failed again: %s", now.Why)
			}
			c.Say("Started %s", name)
			return nil
		}
	}
	return errors.New("that service or group is not watched here")
}

func setWatch(m *settings.Machine, opt, name, value string) error {
	if opt == "--watch" && value == "" {
		delete(m.Watch, name)
		return nil
	}
	w, known := m.Watch[name]
	if !known && opt != "--watch" {
		return fmt.Errorf("no watched group %s. Add it with --watch %s=PATTERN", name, name)
	}
	switch opt {
	case "--watch":
		w.Services = strings.Split(value, ",")
		for _, p := range w.Services {
			if e := service.Pattern(p); e != nil {
				return e
			}
		}
	case "--watch-project":
		w.Project = value
	case "--watch-report":
		w.Report = value
	case "--watch-protect":
		if value != "yes" && value != "no" {
			return errors.New("--watch-protect needs NAME=yes or NAME=no")
		}
		w.Protected = value == "yes"
	}
	if m.Watch == nil {
		m.Watch = map[string]settings.Watch{}
	}
	m.Watch[name] = w
	return nil
}
