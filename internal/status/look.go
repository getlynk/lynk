package status

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/getlynk/lynk/internal/artifact"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/cron"
	"github.com/getlynk/lynk/internal/disk"
	"github.com/getlynk/lynk/internal/hook"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/site"
	"github.com/getlynk/lynk/internal/work"
)

type view = artifact.View
type row = artifact.Row

const sideways = 200 // rows of one kind. More would fill the agent's context

// Look answers the tool of the same name: LYNK's state as an agent reads it and as its card shows it, in the words of
// the page.
func Look(commands cli.Commands) artifact.Look {
	return func(c *cli.Ctx, n *node.Node, noun, name string, log bool) (view, error) {
		looks, err := n.Looks(c)
		if err != nil {
			return view{}, err
		}
		l := looker{n.Settings(), looks, time.Now()}
		v, err := l.view(noun, name)
		if err != nil || !log {
			return v, err
		}
		if name == "" || noun == "status" || noun == "work" || noun == "disk" {
			return v, errors.New("a site, cron, hook or server has a log. Give its name")
		}
		line := []string{noun, "logs", name}
		if on, server, ok := strings.Cut(v.Name, "/"); ok {
			line = []string{noun, "logs", server, "--on", on}
		}
		ctx, cancel := context.WithTimeout(c, 20*time.Second) // a run that goes on would never end
		defer cancel()
		var out, problem bytes.Buffer
		commands.Main(ctx, line, strings.NewReader(""), &out, &problem)
		if v.Log = strings.TrimSpace(out.String()); v.Log == "" {
			v.Log = cmp.Or(strings.TrimSpace(problem.String()), "The log is empty.")
		}
		if cut := len(v.Log) - 8000; cut > 0 {
			for !utf8.RuneStart(v.Log[cut]) {
				cut++
			}
			v.Log = "…" + v.Log[cut:]
		}
		return v, nil
	}
}

type looker struct {
	f     settings.Files
	looks map[string]node.Look
	now   time.Time
}

func (l looker) view(noun, name string) (view, error) {
	v := view{Noun: noun, Name: name, Title: name, At: l.now.UTC().Truncate(time.Second), Link: site.PageAddress(l.f) + "#home"}
	if name != "" {
		v.Link = site.PageAddress(l.f) + "#" + noun + ":" + name
	}
	var err error
	switch noun {
	case "status":
		if name != "" {
			return v, errors.New("status has no name")
		}
		l.status(&v)
	case "disk":
		if name == "" {
			v.Link = site.PageAddress(l.f) + "#disks"
		}
		err = l.disks(&v)
	case "site":
		err = l.sites(&v)
	case "cron":
		err = l.crons(&v)
	case "hook":
		err = l.hooks(&v)
	case "server":
		err = l.servers(&v)
	case "work":
		err = l.work(&v)
	default:
		err = errors.New("look at status, site, cron, hook, server, work or disk")
	}
	for i := range v.Sections {
		if s := &v.Sections[i]; len(s.Rows) > sideways {
			s.Title += fmt.Sprintf(" (%d of %d)", sideways, len(s.Rows))
			s.Rows = s.Rows[:sideways]
		}
	}
	return v, err
}

// away also covers a machine that never told anything.
func (l looker) away(machine string) bool {
	look, ok := l.looks[machine]
	return !ok || look.Away
}

func (l looker) status(v *view) {
	v.Title, v.State = "LYNK", "All good"
	r := Inspect(l.f, l.looks, l.now)
	var fixes, machines []row
	for _, x := range r.Fixes {
		f := row{Title: x.What, Text: x.About, Bad: true, Command: x.Command, Ask: x.Ask, Link: x.Link}
		if w := strings.Fields(x.Command); len(w) == 4 && w[2] == "show" && slices.Contains([]string{"site", "cron", "hook", "work", "disk"}, w[1]) {
			f.Noun, f.Name = w[1], w[3]
		}
		if x.Agent == "working" {
			f.State = "An agent is on it"
		}
		fixes = append(fixes, f)
	}
	if len(fixes) > 0 {
		v.State, v.Bad = "Needs a look", true
	}
	for _, m := range l.f.Machines() {
		x := row{Title: m.Name, State: "Ready"}
		var f machine.Facts
		if l.away(m.Name) {
			x.State, x.At = "Away", l.looks[m.Name].At
			x.Bad = m.AlwaysOn
		} else if l.looks[m.Name].Part("machine", &f) {
			x.Text = fmt.Sprintf("%d%% busy, %s memory free, %s disk free", int(f.Busy*100), size(f.MemFree), size(f.DiskFree))
			if len(f.Threads) > 0 {
				x.State = "Running"
				x.Text = plural(len(f.Threads), "agent") + ", " + x.Text
			}
		}
		machines = append(machines, x)
	}
	v.Add("Needs a look", fixes)
	v.Add("Machines", machines)
}

func diskSize(b int64) string {
	if b < 0 {
		return "-" + size(-b)
	}
	return cmp.Or(size(b), "0 MB")
}

func (l looker) disks(v *view) error {
	bad := func(d disk.DiskInfo) bool { return d.Level == "emergency" || d.Level == "tight" }
	space := func(free, total int64) string { return diskSize(free) + " free of " + diskSize(total) }
	one := func(m settings.Machine) (row, disk.Told) {
		x := row{Title: m.Name, Noun: "disk", Name: m.Name, State: "Waiting"}
		look := l.looks[m.Name]
		var t disk.Told
		if look.Part("disk", &t) && len(t.Disks) > 0 {
			d := t.Disks[0]
			x.State, x.Text = capital(d.Level), space(d.Free, d.Total)
			x.Bad = slices.ContainsFunc(t.Disks, bad)
			anyPerDiskGrowth := false
			for i, dd := range t.Disks {
				if dd.Growth == nil {
					continue
				}
				anyPerDiskGrowth = true
				kind := "home"
				if dd.Mount == "/tmp" {
					kind = "tmpfs"
				} else if i > 0 {
					kind = "data"
				}
				if kind != "tmpfs" && dd.Growth.DaysLeft != nil && *dd.Growth.DaysLeft < disk.RegrowthDays(kind) {
					x.Bad = true
				}
			}
			if days := t.Growth.DaysLeft; days != nil && *days < 14 {
				x.Text += fmt.Sprintf(", %.1f days to the floor", *days)
				if !anyPerDiskGrowth {
					x.Bad = x.Bad || *days < 7
				}
			}
		} else {
			var f machine.Facts
			if look.Part("machine", &f) && f.Disk > 0 {
				x.State, x.Text = "", space(f.DiskFree, f.Disk)
			}
		}
		if l.away(m.Name) {
			x.State, x.At, x.Bad, x.Text = "Away", look.At, m.AlwaysOn, ""
		}
		return x, t
	}
	if v.Name == "" {
		var rows []row
		for _, m := range l.f.Machines() {
			x, _ := one(m)
			rows = append(rows, x)
		}
		return v.List("Disks", rows)
	}
	m, err := l.f.Machine(v.Name)
	if err != nil {
		return err
	}
	x, t := one(m)
	v.Take(x)
	if !x.At.IsZero() {
		v.At = x.At
	}
	if len(t.Disks) == 0 {
		v.Add("Disks", []row{x})
		return nil
	}
	var disks, categories []row
	for i, d := range t.Disks {
		text := space(d.Free, d.Total) + ", " + diskSize(d.Reserved) + " reserved"
		isBad := bad(d)
		if d.Mount != "/tmp" && d.Growth != nil && d.Growth.DaysLeft != nil {
			limit := disk.RegrowthDays("home")
			if i > 0 {
				limit = disk.RegrowthDays("data")
				text += fmt.Sprintf(", %.1f days to the floor", *d.Growth.DaysLeft)
			}
			isBad = isBad || *d.Growth.DaysLeft < limit
		}
		disks = append(disks, row{Title: d.Mount, Text: text, State: capital(d.Level), Bad: isBad})
	}
	v.Add("Disks", disks)
	for _, c := range t.Breakdown {
		categories = append(categories, row{Title: c.Name, Text: diskSize(c.Bytes)})
	}
	v.Add("What uses space", categories)
	g := t.Growth
	var growth []row
	for _, item := range []struct {
		title string
		rate  *int64
	}{{"1 day", g.D1}, {"7 days", g.D7}, {"28 days", g.D28}} {
		if item.rate != nil {
			growth = append(growth, row{Title: item.title, Text: diskSize(*item.rate) + "/day"})
		}
	}
	if g.DaysLeft != nil {
		growth = append(growth, row{Title: "Days to the floor", Text: fmt.Sprintf("%.1f", *g.DaysLeft), Bad: *g.DaysLeft < 7})
	}
	for _, item := range t.Growers {
		growth = append(growth, row{Title: item.Name, Text: diskSize(item.Delta)})
	}
	v.Add("Growth", growth)
	cleanup := []row{{Title: "Last", At: t.Last}, {Title: "Next", At: t.Next}}
	if t.Warning != "" {
		cleanup = append(cleanup, row{Title: "Warning", Text: t.Warning, Bad: true})
	}
	v.Add("Cleanup", cleanup)
	return nil
}

func (l looker) sites(v *view) error {
	one := func(s site.Site) (row, site.State) {
		var told site.Told
		l.looks[s.On].Part("sites", &told)
		st := told[s.Name]
		x := row{Title: s.Name, Noun: "site", Name: s.Name, Link: site.Address(l.f, s), State: capital(cmp.Or(st.State, "waiting"))}
		x.Bad = slices.Contains([]string{"failed", "unhealthy"}, st.State)
		if !s.Stopped.IsZero() {
			x.State, x.Bad = "Stopped", false
		}
		if st.DiskError {
			x.State, x.Bad = "Needs a look", true
		}
		access := "private"
		if s.Password != "" {
			access = "password"
		} else if s.Public {
			access = "public"
		}
		x.Text = l.on(s.On) + ", " + access
		return x, st
	}
	if v.Name == "" {
		var rows []row
		for _, s := range site.All(l.f) {
			x, _ := one(s)
			rows = append(rows, x)
		}
		return v.List("Sites", rows)
	}
	s, err := site.Get(l.f, v.Name)
	if err != nil {
		return err
	}
	x, st := one(s)
	v.Take(x)
	facts := []row{{Title: "Address", Text: x.Link, Link: x.Link}, {Title: "Machine", Text: x.Text}}
	if x.Bad || st.State == "waiting" {
		facts = append(facts, row{Title: "Reason", Text: st.Text, Bad: x.Bad})
	}
	facts = append(facts, row{Title: "Checked", At: st.Checked}, row{Title: "Backup", At: st.LastBackup, Bad: st.BackupFailed, Text: map[bool]string{true: "The last one failed"}[st.BackupFailed]}, row{Title: "Expires", At: s.Until})
	v.Add("Now", facts)
	var versions, containers []row
	for _, x := range st.Versions {
		r := row{Title: "Version " + strconv.Itoa(x.N), Text: strings.Join(slices.DeleteFunc([]string{x.By, short(x.Commit)}, empty), ", "), At: x.At}
		if x.N == s.Version {
			r.State = "Live"
		}
		versions = append(versions, r)
	}
	slices.SortStableFunc(versions, func(a, b row) int { return b.At.Compare(a.At) })
	for _, x := range st.Containers {
		containers = append(containers, row{Title: x.Service, Text: size(x.Memory) + " memory", State: capital(cmp.Or(x.Health, x.State)), Bad: x.Health == "unhealthy"})
	}
	v.Add("Versions", versions[:min(5, len(versions))])
	v.Add("Containers", containers)
	return nil
}

func (l looker) crons(v *view) error {
	one := func(name string) (row, settings.Cron, cron.State, error) {
		c, err := l.f.Cron(name)
		var told cron.Told
		l.looks[c.On].Part("crons", &told)
		st := told[name]
		x := row{Title: name, Noun: "cron", Name: name, Text: l.on(c.On) + ", " + c.When, State: "No runs yet"}
		if len(st.Last) > 0 {
			last := result(st.Last[0].Exit, st.Last[0].Why)
			x.State, x.At, x.Bad = last, st.Last[0].Start, last == "Failed" && !c.Paused
		}
		switch {
		case st.Problem != "":
			x.State, x.Bad = "Needs a look", true
		case st.Running != nil:
			x.State, x.At, x.Bad = "Running", st.Running.Start, false
		case c.Paused:
			x.State = "Paused"
		}
		return x, c, st, err
	}
	if v.Name == "" {
		var rows []row
		for _, name := range l.f.Names("crons") {
			if x, _, _, err := one(name); err == nil {
				rows = append(rows, x)
			}
		}
		return v.List("Crons", rows)
	}
	x, c, st, err := one(v.Name)
	if err != nil {
		return err
	}
	v.Take(x)
	facts := []row{{Title: "Problem", Text: st.Problem, Bad: true}, {Title: "Machine", Text: l.on(c.On)}, {Title: "Schedule", Text: strings.TrimSpace(c.When + " " + c.Zone)}}
	if !c.Paused {
		facts = append(facts, row{Title: "Next run", At: st.Next})
	}
	v.Add("Now", append(facts, row{Title: "Command", Text: c.Command}))
	var runs []row
	if r := st.Running; r != nil {
		runs = append(runs, row{Title: r.By, State: "Running", At: r.Start})
	}
	for _, r := range st.Last[:min(8, len(st.Last))] {
		runs = append(runs, ended(r.By, r.Exit, r.Why, r.Start, r.Duration))
	}
	v.Add("Runs", runs)
	return nil
}

func (l looker) hooks(v *view) error {
	one := func(name string) (row, settings.Hook, hook.State, error) {
		h, err := l.f.Hook(name)
		var told hook.Told
		l.looks[h.On].Part("hooks", &told)
		st, ok := told[name]
		if ok && st.Hook != "" && st.Hook != h.ID { // of an older hook with this name
			st, ok = hook.State{}, false
		}
		access := map[string]string{"": "only the network", "funnel": "public via Tailscale Funnel"}[h.Via]
		x := row{Title: name, Noun: "hook", Name: name, Text: l.on(h.On) + ", " + cmp.Or(access, "public"), State: "Ready"}
		if st.Waiting > 0 {
			x.Text += ", " + strconv.Itoa(st.Waiting) + " waiting"
		}
		if len(st.Last) > 0 {
			x.At = st.Last[0].Start
		}
		switch {
		case st.Problem != "":
			x.State, x.Bad = "Needs a look", true
		case h.Paused:
			x.State = "Stopped"
		case st.Running != nil:
			x.State, x.At = "Running", st.Running.Start
		case !ok:
			x.State = "No report"
		case len(st.Last) > 0 && result(st.Last[0].Exit, st.Last[0].Why) == "Failed":
			x.State, x.Bad = "Failed", true
		}
		return x, h, st, err
	}
	if v.Name == "" {
		var rows []row
		for _, name := range l.f.Names("hooks") {
			if x, _, _, err := one(name); err == nil {
				rows = append(rows, x)
			}
		}
		return v.List("Hooks", rows)
	}
	x, h, st, err := one(v.Name)
	if err != nil {
		return err
	}
	v.Take(x)
	v.Add("Now", []row{{Title: "Problem", Text: st.Problem, Bad: true}, {Title: "Machine", Text: x.Text}, {Title: "Command", Text: h.Command}})
	var runs []row
	if r := st.Running; r != nil {
		runs = append(runs, row{Title: "via " + r.Via, State: "Running", At: r.Start})
	}
	for _, r := range st.Last[:min(8, len(st.Last))] {
		runs = append(runs, ended("via "+r.Via, r.Exit, r.Why, r.Start, r.Duration))
	}
	v.Add("Runs", runs)
	return nil
}

// servers have the name MACHINE/NAME here, because two machines often run the same one.
func (l looker) servers(v *view) error {
	type found struct {
		row
		s project.Server
	}
	var all []found
	for _, m := range l.f.Machines() {
		var told project.Servers
		l.looks[m.Name].Part("servers", &told)
		for i, s := range slices.Concat(told.Running, told.Stopped) {
			var ports []string
			for _, p := range s.Ports {
				ports = append(ports, strconv.Itoa(p))
			}
			x := row{Title: s.Name, Noun: "server", Name: m.Name + "/" + s.Name, State: "Running", Text: strings.Join(slices.DeleteFunc([]string{l.on(m.Name), s.Kind, strings.Join(ports, " ")}, empty), ", ")}
			if l.away(m.Name) {
				x.State = "Away"
			} else if i >= len(told.Running) {
				x.State = "Stopped"
			}
			all = append(all, found{x, s})
		}
	}
	if v.Name == "" {
		var rows []row
		for _, x := range all {
			if x.s.Note != "protected" { // of the system, LYNK and T3. Their names still work
				rows = append(rows, x.row)
			}
		}
		return v.List("Servers", rows)
	}
	all = slices.DeleteFunc(all, func(x found) bool { return x.Name != v.Name && x.s.Name != v.Name })
	if len(all) == 0 {
		return errors.New("no such server. Look without a name to see all")
	}
	x := all[0]
	if slices.ContainsFunc(all, func(y found) bool { return y.Name != x.Name }) {
		return errors.New("several machines have this one. Give it as MACHINE/NAME")
	}
	v.Take(x.row)
	v.Name = x.Name
	on, name, _ := strings.Cut(x.Name, "/")
	v.Link = site.PageAddress(l.f) + "#server:" + on + ":" + name
	v.Add("Now", []row{{Title: "Machine", Text: x.Text}, {Title: "Project", Text: x.s.Project}, {Title: "Folder", Text: x.s.Dir}, {Title: "Command", Text: x.s.Command}, {Title: "Since", At: x.s.Since}, {Title: "Memory", Text: size(x.s.Memory)}, {Title: "Note", Text: x.s.Note}})
	return nil
}

func (l looker) work(v *view) error {
	var told work.Told
	l.looks[l.f.Network().Hub].Part("work", &told)
	var rows []row
	for _, w := range told {
		x := row{Title: w.Key, Noun: "work", Name: w.Key, Text: strings.Join(slices.DeleteFunc([]string{w.Project, l.on(w.Machine)}, empty), ", "), At: w.Made, State: capital(w.Status)}
		switch w.Status {
		case "completed":
			x.State = "Done"
		case "unconfirmed":
			x.State, x.Bad = "Needs a look", true
		case "failed":
			x.Bad = true
		}
		if v.Name == w.Key {
			v.Take(x)
			thread := row{Title: "Thread", Link: w.Link}
			if w.Link != "" {
				thread.Text = "in T3 Code"
			}
			v.Add("Now", []row{{Title: "Problem", Text: w.Problem, Bad: true}, thread, {Title: "Machine", Text: x.Text}, {Title: "Started", At: w.Made}, {Title: "Ended", At: w.Ended}, {Title: "Started by", Text: w.By}, {Title: "Model", Text: w.Model}, {Title: "Folder", Text: w.Dir}, {Title: "Commit", Text: short(w.Commit)}})
			return nil
		}
		rows = append(rows, x)
	}
	if v.Name != "" {
		return errors.New("no such work. Look without a name to see all")
	}
	return v.List("Work", rows)
}

func (l looker) on(machine string) string {
	if machine != "" && l.away(machine) {
		return machine + " (away)"
	}
	return machine
}

func ended(by string, exit int, why string, start time.Time, took time.Duration) row {
	x := row{Title: by, State: result(exit, why), At: start, Text: "took " + took.Round(time.Second).String()}
	if x.Bad = x.State == "Failed"; x.Bad {
		x.Text = cmp.Or(why, "error code "+strconv.Itoa(exit)) + ", " + x.Text
	}
	return x
}
func result(exit int, why string) string {
	if exit != 0 || why != "" {
		return "Failed"
	}
	return "Done"
}
func empty(s string) bool { return s == "" }
func short(commit string) string {
	return commit[:min(8, len(commit))]
}
func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
func plural(n int, word string) string {
	return fmt.Sprintf("%d %s%s", n, word, strings.Repeat("s", min(1, max(0, n-1))))
}
func size(b int64) string {
	if b == 0 {
		return ""
	}
	if b < 1e9 {
		return fmt.Sprintf("%d MB", b/1e6)
	}
	return fmt.Sprintf("%.0f GB", float64(b)/1e9)
}
