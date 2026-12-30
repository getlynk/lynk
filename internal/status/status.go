// Package status turns the latest reports into the same advice on the page and in the terminal.
package status

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/artifact"
	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/cron"
	"github.com/getlynk/lynk/internal/disk"
	"github.com/getlynk/lynk/internal/hook"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/runner"
	"github.com/getlynk/lynk/internal/service"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/site"
	"github.com/getlynk/lynk/internal/work"
)

var Command = cli.Command{Noun: "admin", Verb: "status", Summary: "see what needs attention and how to fix it", Run: run}

type Fix struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	What     string `json:"what"`
	About    string `json:"about"`
	Command  string `json:"command"`
	Ask      bool   `json:"ask"`
	Key      string `json:"key,omitempty"`
	Agent    string `json:"agent,omitempty"`
	Link     string `json:"link,omitempty"`
	Why      string `json:"why,omitempty"`
	At       string `json:"at,omitempty"`
	Send     string `json:"send,omitempty"`
}
type Report struct {
	Fixes []Fix
	Muted []Fix // only on the detail page
	Next  []cli.Next
}

func run(c *cli.Ctx) error {
	looks, err := c.Node.Looks(c)
	if err != nil {
		return err
	}
	machine.PrintList(c, looks)
	states := map[string]service.State{}
	for _, name := range []string{"lynk", "lynk-gateway"} {
		s, e := service.Look(c, name)
		if e != nil {
			s.Why = "cannot reach the service manager"
		}
		states[name] = s
		if s.Running {
			c.Say("%s running (pid %d)", name, s.PID)
		} else if s.Exists {
			c.Say("%s stopped %s", name, s.Why)
		}
	}
	c.Set("services", states)
	r := Inspect(c.Node.Settings(), looks, time.Now())
	c.Set("fixes", r.Fixes)
	c.Set("next", r.Next)
	if len(r.Fixes) == 0 {
		c.Say("Nothing needs fixing.")
	} else {
		c.Attention()
		c.Say("\nTo fix")
		for _, x := range r.Fixes {
			ask := ""
			if x.Ask {
				ask = " (ask first)"
			}
			c.Say("  %s: %s  %s%s", x.What, x.About, x.Command, ask)
			switch x.Agent {
			case "working":
				c.Say("    An agent is on it  %s", x.Link)
			case "looked":
				at, _ := time.Parse(time.RFC3339, x.At)
				c.Say("    An agent looked · %s  %s", at.Local().Format("2006-01-02 15:04"), strings.TrimSpace(x.Link+"  "+x.Send))
			case "none":
				text := "No agent was sent"
				if x.Why != "" {
					text += " · " + x.Why
				}
				c.Say("    %s · %s", text, x.Send)
			}
		}
	}
	if len(r.Next) > 0 {
		c.Say("\nNext")
		for _, n := range r.Next {
			c.Say("  %s  %s", n.Why, n.Command)
		}
	}
	return nil
}

func (r *Report) add(code, severity, what, about, command string, ask bool) *Fix {
	text := []rune(strings.Join(strings.Fields(about), " "))
	if len(text) > 200 {
		text = append(text[:199], '…')
	}
	r.Fixes = append(r.Fixes, Fix{Code: code, Severity: severity, What: what, About: string(text), Command: command, Ask: ask})
	return &r.Fixes[len(r.Fixes)-1]
}
func (r *Report) failure(muted bool, code, what, about, command string) *Fix {
	if !muted {
		return r.add(code, "error", what, about, command, false)
	}
	r.Muted = append(r.Muted, Fix{})
	return &r.Muted[len(r.Muted)-1]
}

func (x *Fix) agent(l node.Look, run, key, send string) {
	var agents notify.Told
	if !l.Part("agents", &agents) {
		return
	}
	x.Key, x.Agent, x.Send = key, "none", send
	a := agents.Current(key)
	if strings.HasPrefix(key, "site/") {
		a = agents.SiteAgent(key)
		x.Key = key[:strings.LastIndexByte(key, '/')]
	}
	if a == nil {
		return
	}
	x.Why = a.Why
	if a.Thread == "" {
		return
	}
	x.Link, x.At, x.Agent = a.Link, a.Started.Format(time.RFC3339), "looked"
	if !a.Finished {
		x.Agent = "working"
	}
	if !a.CanFix(run) {
		x.Send = ""
	}
}
func (r *Report) suggest(command, why string) {
	if len(r.Next) < 3 {
		r.Next = append(r.Next, cli.Next{Command: command, Why: why})
	}
}

// Inspect uses only current reports. Away machines retain old parts,
// which say nothing about what needs fixing now.
func Inspect(f settings.Files, looks map[string]node.Look, now time.Time) Report {
	r := Report{Fixes: []Fix{}, Next: []cli.Next{}}
	n := f.Network()
	rev := f.Rev
	if h, ok := looks[n.Hub]; ok && !h.Away && h.Rev != "" {
		rev = h.Rev
	}
	always := 0
	versions := map[string]bool{}
	configuredT3 := false
	online := map[string]node.Look{}
	for _, m := range f.Machines() {
		configuredT3 = configuredT3 || m.T3 != ""
		if m.AlwaysOn {
			always++
		}
		l, ok := looks[m.Name]
		if !ok || l.Away {
			if m.AlwaysOn {
				r.add("machine_away", "error", m.Name, "not answering", "lynk machine doctor "+m.Name, false)
			}
			continue
		}
		online[m.Name] = l
		if l.Version != "" {
			versions[l.Version] = true
		}
	}
	if len(versions) > 1 {
		r.add("versions_apart", "warning", "LYNK", "machines run different versions", "lynk admin update --all", true)
	}
	alone := len(f.Machines()) < 2
	if alone {
		hub, _ := f.Machine(n.Hub)
		r.Next = append(r.Next, cli.Next{Command: machine.Installer(hub.Host), Why: "Only this machine has your settings, keys and artifacts. Run this on another computer to keep a copy.", Ask: true})
	}
	if always == 0 {
		r.suggest("lynk machine set NAME --always-on yes", "Sites and crons need a machine that stays on.")
	} else if always < 2 && !alone {
		r.suggest("lynk machine set NAME --always-on yes", "Add another machine that stays on.")
	}
	for _, name := range slices.Sorted(maps.Keys(online)) {
		l := online[name]
		if l.Hub != "" && l.Hub != n.Hub && l.Term == n.Term {
			r.conflict()
		} else if rev != "" && l.Rev != "" && l.Rev != rev {
			r.add("settings_behind", "warning", name, "settings differ from the hub", "lynk machine doctor "+name, false)
		}
		r.machine(name, l, online)
	}
	if h, ok := online[n.Hub]; ok {
		r.hub(n, h, online, now, alone)
		r.work(h, online)
		r.tasks(f, h, online)
	}
	r.sites(f, online, now)
	r.jobs(f, online, now)
	if n.Notify.T3 != nil {
		configuredT3 = *n.Notify.T3
	}
	if n.Notify.Ntfy == "" && n.Notify.Webhook == "" && !configuredT3 {
		r.suggest("lynk admin notify", "Check where notifications go.")
	}
	// Critical, error, warning. Sort ties as well, including parts stored in maps.
	slices.SortFunc(r.Fixes, func(a, b Fix) int {
		return cmp.Or(cmp.Compare(a.Severity, b.Severity), cmp.Compare(a.What, b.What), cmp.Compare(a.Code, b.Code), cmp.Compare(a.About, b.About))
	})
	r.Fixes = slices.Compact(r.Fixes)
	return r
}

func (r *Report) conflict() {
	r.add("hub_conflict", "critical", "Hub", "two hubs claim the same term. Check both copies before recovering one", "lynk admin recover --force", true)
}
func (r *Report) hub(n settings.Network, h node.Look, online map[string]node.Look, now time.Time, alone bool) {
	var move string
	var facts machine.Facts
	h.Part("machine", &facts)
	h.Part("move_problem", &move)
	paused, overdue := false, false
	for _, p := range facts.Problems {
		switch p.What {
		case "hub move":
			move = cmp.Or(move, p.Do, "interrupted")
		case "hub paused":
			paused = true
		case "hub backup overdue":
			overdue = true
		}
	}
	if !slices.ContainsFunc(r.Fixes, func(x Fix) bool { return x.Code == "hub_conflict" }) {
		if move != "" {
			r.add("hub_move", "critical", "Hub", "move interrupted. Recover on "+n.Hub+" only if the new hub is lost", "lynk admin recover --force", true)
		} else if paused {
			r.add("hub_paused", "warning", "Hub", "writes paused during a move", "lynk machine doctor "+n.Hub, false)
		}
	}
	if alone { // it is under Next: nothing is broken
		return
	}
	if n.Backup == "" || n.Backup == n.Hub {
		r.add("hub_backup_missing", "error", "Hub", "no other machine keeps a backup", "lynk admin backup", false)
		return
	}
	if _, ok := online[n.Backup]; !ok {
		return
	}
	var b artifact.BackupStatus
	known := online[n.Backup].Part("backup", &b) || h.Part("backup", &b)
	switch {
	case known && (b.Failures > 0 || b.Problem != "") || overdue:
		r.add("hub_backup", "error", "Hub", "backup failed or overdue", "lynk admin backup --status", false)
	case known && (b.Last == "" || now.Sub(b.LastCopy()) >= 24*time.Hour):
		r.add("hub_backup", "error", "Hub", "no checked backup in the last day", "lynk admin backup", false)
	}
}
func (r *Report) machine(name string, l node.Look, online map[string]node.Look) {
	doctor := "lynk machine doctor " + name
	var facts machine.Facts
	l.Part("machine", &facts)
	var dt disk.Told
	hasDisk := l.Part("disk", &dt)
	watchedMounts := map[string]bool{}
	hasTmp := false
	for _, d := range dt.Disks {
		watchedMounts[d.Mount] = true
		if d.Mount == "/tmp" {
			hasTmp = true
		}
	}
	full := facts.Disk > 0 && facts.DiskFree <= min(facts.Disk/10, 20e9)
	for _, p := range facts.Problems {
		if hasDisk {
			if p.What == "disk" && len(dt.Disks) > 0 || p.What == "temporary folder" && hasTmp {
				continue
			}
			if mount, ok := strings.CutPrefix(p.What, "disk "); ok && watchedMounts[mount] {
				continue
			}
		}
		switch p.What {
		case "hub conflict":
			r.conflict()
			continue
		case "hub paused", "hub move", "hub backup overdue", "always-on machine":
			continue
		case "disk":
			full = true
			continue
		}
		if strings.HasPrefix(p.What, "reach ") || strings.HasPrefix(p.What, "old version on ") || strings.HasPrefix(p.What, "version with ") || strings.HasPrefix(p.What, "settings with ") || strings.HasPrefix(p.What, "hook gateway ") {
			continue
		}
		if peer, ok := strings.CutPrefix(p.What, "T3 link to "); ok {
			if _, up := online[peer]; !up {
				continue
			}
		}
		cmd := doctor
		if p.Fix {
			cmd += " --fix"
		}
		r.add("doctor", "warning", name+" · "+p.What, cmp.Or(p.Do, "check this machine"), cmd, false)
	}
	clean := "lynk disk clean --dry-run --on " + name
	if hasDisk {
		show := "lynk disk show " + name
		anyPerDiskGrowth := false
		for i, d := range dt.Disks {
			kind := "data"
			if d.Mount == "/tmp" {
				kind = "tmp"
			} else if i == 0 {
				kind = "home"
			}
			switch d.Level {
			case "emergency":
				code, about, cmd := "disk_full", d.Mount+" is nearly full", clean
				if kind == "tmp" {
					code, about = "disk_tmp_full", "temporary folder nearly full"
				} else if kind == "data" {
					cmd = show
				}
				r.add(code, "error", name, about, cmd, false).agent(l, "", "disk/"+name+"/"+kind, "lynk disk fix "+name)
			case "tight":
				about := d.Mount + " is getting low on free space"
				if kind == "tmp" {
					about = "temporary folder getting full"
				}
				r.add("disk_tight", "warning", name, about, show, false)
			}
			if d.Growth != nil {
				anyPerDiskGrowth = true
				if kind != "tmp" && d.Growth.DaysLeft != nil && *d.Growth.DaysLeft < disk.RegrowthDays(kind) {
					about := fmt.Sprintf("free space projected to hit floor in %.1f days", *d.Growth.DaysLeft)
					if kind == "data" {
						about = fmt.Sprintf("%s free space projected to hit floor in %.1f days", d.Mount, *d.Growth.DaysLeft)
					}
					r.add("disk_regrowth", "warning", name, about, show, false)
				}
			}
		}
		if !anyPerDiskGrowth {
			if days := dt.Growth.DaysLeft; days != nil && *days < 7 {
				r.add("disk_regrowth", "warning", name, fmt.Sprintf("free space projected to hit floor in %.1f days", *days), show, false)
			}
		}
	} else if full {
		r.add("disk_full", "error", name, "disk nearly full", clean, false)
	}
	var watched []machine.Watched
	l.Part("watched", &watched)
	for _, w := range watched {
		if !w.OK {
			var down []string
			for _, d := range w.Down {
				down = append(down, d.Name+" "+d.What)
			}
			r.failure(w.Hidden, "service_down", w.Name+" on "+name, cmp.Or(strings.Join(down, ", "), "watched services need attention"), "lynk machine watch logs "+w.Name+" --on "+name).agent(l, "", "watch/"+name+"/"+w.Name, "lynk machine watch fix "+w.Name+" --on "+name)
		}
	}
	var checkouts project.Projects
	l.Part("projects", &checkouts)
	for project, x := range checkouts {
		if x.Problem != "" || x.Behind > 0 && x.Ahead+x.Changed > 0 {
			r.add("project_conflict", "warning", project+" on "+name, "project cannot sync cleanly", "lynk project show "+project+" --on "+name, false)
		}
	}
	var gates map[string]string
	l.Part("hook-gateway", &gates)
	for route, problem := range gates {
		if problem != "" {
			r.add("hook_gateway", "error", "Hooks on "+name+" · "+route, problem, doctor, false)
		}
	}
}

func (r *Report) sites(f settings.Files, online map[string]node.Look, now time.Time) {
	reports := map[string]site.Told{}
	for name, l := range online {
		var t site.Told
		if l.Part("sites", &t) {
			reports[name] = t
		}
	}
	for _, s := range site.All(f) {
		st, ok := reports[s.On][s.Name]
		if !ok {
			continue
		}
		show := "lynk site show " + s.Name
		what := "Site " + s.Name
		switch {
		case st.Undo:
			r.add("restore_interrupted", "critical", what, "restore interrupted. Undo replaces the restored data", "lynk site restore "+s.Name+" --undo", true).agent(online[s.On], "", "site/"+s.Name+"/journal", "lynk site fix "+s.Name)
			continue
		case st.DiskError:
			r.add("site_disk", "critical", what, "data could not be read", show, false).agent(online[s.On], "", "site/"+s.Name+"/disk", "lynk site fix "+s.Name)
			continue
		case st.State == "waiting" && strings.Contains(st.Text, "switch"):
			r.add("site_move", "error", what, "waiting for a switch to finish", show, false).agent(online[s.On], "", "site/"+s.Name+"/journal", "lynk site fix "+s.Name)
			continue
		case !s.Stopped.IsZero() || !s.Until.IsZero() && !s.Until.After(now):
			continue
		case slices.Contains([]string{"failed", "unhealthy", "waiting"}, st.State):
			r.add("site_problem", "error", what, cmp.Or(st.Text, st.State), show, false).agent(online[s.On], "", "site/"+s.Name+"/health", "lynk site fix "+s.Name)
		}
		if slices.ContainsFunc(st.Keys, func(k site.KeyNeed) bool { return k.Need == "required" && !k.Set }) {
			r.add("keys_missing", "warning", what, "needs keys before the next version can start", show, false)
		}
		if !st.Cert.IsZero() && st.Cert.Before(now.Add(10*24*time.Hour)) {
			r.add("certificate", "error", what, "certificate expires "+st.Cert.Format(time.DateOnly), show, false).agent(online[s.On], "", "site/"+s.Name+"/certificate", "lynk site fix "+s.Name)
		}
		if s.Backup == nil || s.Backup.To == "" {
			if len(s.Data) > 0 {
				r.suggest("lynk site backup "+s.Name+" --to MACHINE", "Back up "+s.Name+" on another machine.")
			}
			continue
		}
		if _, up := online[s.Backup.To]; !up {
			continue
		}
		overdue := !st.NextBackup.IsZero() && st.NextBackup.Before(now.Add(-time.Minute)) && st.NextBackup.After(st.LastBackup)
		if st.BackupFailed || overdue {
			r.add("site_backup", "error", what, "backup failed or overdue", "lynk site backup "+s.Name, true).agent(online[s.On], "", "site/"+s.Name+"/backup", "lynk site fix "+s.Name)
		}
	}
}

func (r *Report) jobs(f settings.Files, online map[string]node.Look, now time.Time) {
	var runs []runner.Run
	for _, l := range online {
		var t runner.Told
		l.Part("runners", &t)
		runs = append(runs, t.Runs...)
	}

	for name, l := range online {
		var crons cron.Told
		l.Part("crons", &crons)
		for id, x := range crons {
			c, e := f.Cron(id)
			if e != nil || c.On != name {
				continue
			}
			if x.Problem != "" || len(x.Last) > 0 && x.Last[0].Exit != 0 {
				var run string
				if len(x.Last) > 0 && x.Last[0].Exit != 0 {
					run = x.Last[0].ID
				}
				r.failure(c.Paused, "cron_failed", "Cron "+id, cmp.Or(x.Problem, "last run failed"), "lynk cron show "+id).agent(l, run, "cron/"+id, "lynk cron fix "+id)
			} else if !c.Paused && x.Running == nil && !x.Next.IsZero() && x.Next.Before(now.Add(-time.Minute)) {
				r.add("cron_missed", "warning", "Cron "+id, "scheduled run is overdue", "lynk cron show "+id, false)
			}
		}
		var hooks hook.Told
		l.Part("hooks", &hooks)
		for id, x := range hooks {
			h, e := f.Hook(id)
			if e != nil || h.On != name || x.Hook != "" && x.Hook != h.ID {
				continue
			}
			if x.Problem != "" || len(x.Last) > 0 && x.Last[0].Exit != 0 {
				var run string
				if len(x.Last) > 0 && x.Last[0].Exit != 0 {
					run = x.Last[0].ID
				}
				r.failure(h.Paused, "hook_failed", "Hook "+id, cmp.Or(x.Problem, "last delivery failed"), "lynk hook show "+id).agent(l, run, "hook/"+id, "lynk hook fix "+id)
			}
		}
		var runners runner.Told
		l.Part("runners", &runners)
		told := map[string]bool{}
		problem := func(id, why string) {
			if told[id] {
				return
			}
			told[id] = true
			if def, e := f.Runner(id); e == nil && !def.Paused {
				r.add("runner_problem", "error", "Runner "+id, cmp.Or(why, "last job failed"), "lynk runner show "+id, false).agent(online[f.Network().Hub], runner.LastFailure(runs, id), "runner/"+id, "lynk runner fix "+id)
			}
		}
		for id, x := range runners.States {
			if x.Problem != "" {
				problem(id, x.Problem)
			}
		}
		for _, x := range runners.Runs {
			if x.State == "failed" || x.Problem != "" {
				problem(x.Runner, x.Problem)
			}
		}
	}
}
func (r *Report) work(h node.Look, online map[string]node.Look) {
	var list work.Told
	h.Part("work", &list)
	for _, w := range list {
		_, up := online[w.Machine]
		if !slices.Contains([]string{"failed", "unconfirmed", "waiting"}, w.Status) || w.Machine != "" && !up {
			continue
		}
		about := w.Status
		if w.Machine != "" {
			about += " on " + w.Machine
		}
		r.add("work_problem", "error", "Work "+w.Key, about, "lynk work show "+w.Key, false)
	}
}

// Only the latest turn of a task counts. A later answer settles an earlier failure.
func (r *Report) tasks(f settings.Files, h node.Look, online map[string]node.Look) {
	var turns []store.TaskInfo // newest first
	h.Part("tasks", &turns)
	seen := map[string]bool{}
	for _, a := range turns {
		if seen[a.Task] {
			continue
		}
		seen[a.Task] = true
		t, err := f.Task(a.Task)
		_, up := online[a.Machine]
		if err != nil || t.Paused || a.Machine != "" && !up || !slices.Contains([]string{"failed", "question", "unconfirmed"}, a.Status) {
			continue
		}
		r.add("task_problem", "error", "Task "+a.Task, a.Status+" "+a.Problem, "lynk task show "+a.Task, false)
	}
}
