package disk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/telemetry"
)

func Commands() []cli.Command {
	return []cli.Command{
		{Noun: "disk", Verb: "list", Summary: "show free space across machines", Run: list},
		{Noun: "disk", Verb: "show", Summary: "explain disk use and growth", Args: []cli.Arg{cli.Name.Maybe(), cli.Yes("--scan", "measure folders now")}, Run: show},
		{Noun: "disk", Verb: "clean", Summary: "remove unused files", On: true, Args: []cli.Arg{cli.Yes("--dry-run", "preview without deleting"), cli.Option("--tier", "TIER", "how much to clean").Among("safe", "moderate").Or("safe"), cli.Option("--only", "CATEGORY", "limit cleanup to this category").Several(), cli.Yes("--yes", "confirm moderate cleanup")}, Run: clean},
		{Noun: "disk", Verb: "set", Summary: "set disk cleanup and warning limits", Args: []cli.Arg{cli.Name, cli.Option("--auto", "MODE", "automatic cleanup").Among("safe", "off"), cli.Count("--floor-gb", "emergency floor in GB"), cli.Count("--warn-gb", "warning threshold in GB"), cli.Count("--warm-days", "days to keep recent caches"), cli.Option("--freeze", "SPEC", "pause during HH:MM-HH:MM TZ").Several(), cli.Option("--keep", "ITEM", "protect a path or tool").Several(), cli.Option("--all-images", "VALUE", "include unused tagged images in moderate cleanup").Among("yes", "no"), cli.Option("--mount", "PATH", "watch another local disk").Several()}, Run: set},
		{Noun: "disk", Verb: "fix", Summary: "ask an agent to investigate disk use", Args: []cli.Arg{cli.Name}, Run: fix},
	}
}
func list(c *cli.Ctx) error {
	looks, _ := c.Node.Looks(c)
	out := map[string]Told{}
	for name, l := range looks {
		var t Told
		if l.Part("disk", &t) {
			out[name] = t
		}
	}
	if _, ok := out[c.Node.Name]; !ok {
		out[c.Node.Name] = RoundTold(summarize(c.Node, load[State](c.Node, "state.json"), time.Now(), inventory(c.Node, mounts())))
	}
	c.Set("machines", out)
	var names []string
	for name := range out {
		names = append(names, name)
	}
	slices.Sort(names)
	rows := [][]string{{"MACHINE", "MOUNT", "FREE", "TOTAL", "LEVEL"}}
	for _, name := range names {
		for _, d := range out[name].Disks {
			label := name
			if looks[name].Away {
				label += " (away)"
			}
			rows = append(rows, []string{label, d.Mount, fmt.Sprintf("%.1f GB", float64(d.Free)/gb), fmt.Sprintf("%.1f GB", float64(d.Total)/gb), d.Level})
		}
	}
	c.Table(rows)
	return nil
}

type summary struct {
	Machine string    `json:"machine"`
	At      time.Time `json:"at"`
	Away    bool      `json:"away"`
	Overdue string    `json:"overdue,omitempty"`
	Told
	Shared int64            `json:"shared"`
	Unseen int64            `json:"unseen"`
	CanGo  map[string]int64 `json:"can_go"`
}

func report(ctx context.Context, n *node.Node, scan bool) summary {
	now := time.Now()
	st := load[State](n, "state.json")
	ds := inventory(n, mounts())
	cached := load[ScanSnapshot](n, "scan.json")
	if scan {
		ds = Scan(ctx, n)
		if len(ds) > 0 && !ds[0].Partial {
			_ = node.WriteJSON(n.State("disk", "scan.json"), ScanSnapshot{At: now, Breakdown: ds[0].Breakdown})
		}
	} else if len(cached.Breakdown) > 0 && len(ds) > 0 {
		ds[0].Notes = append(ds[0].Notes, "Categories measured "+cached.At.Format(time.RFC3339))
		sum := int64(0)
		for _, c := range cached.Breakdown {
			if c.Name != "cannot-look-inside" {
				sum += c.Bytes
				ds[0].Breakdown = append(ds[0].Breakdown, c)
			}
		}
		ds[0].Unseen = max(0, ds[0].Used-sum)
		ds[0].Shared = max(0, sum-ds[0].Used)
		if ds[0].Unseen > 0 {
			ds[0].Breakdown = append(ds[0].Breakdown, Category{Name: "cannot-look-inside", Bytes: ds[0].Unseen})
		}
	} else if len(ds) > 0 {
		ds[0].Notes = append(ds[0].Notes, "Run lynk disk show "+n.Name+" --scan to measure folders now")
	}
	s := summary{Machine: n.Name, At: now, Told: summarize(n, st, now, ds), CanGo: map[string]int64{"safe": 0, "moderate": 0, "ask": 0, "up_to": 0}}
	st.Freeze = config(n.Me()).Freeze
	s.Overdue = overdue(st, now)
	if len(ds) > 0 {
		s.Shared = ds[0].Shared
		s.Unseen = ds[0].Unseen
	}
	p, e := BuildPlan(ctx, n, Options{DryRun: true, Tier: "moderate"})
	if e == nil && separateTmp() {
		var other Plan
		other, e = BuildPlan(ctx, n, Options{DryRun: true, TmpOnly: true})
		p.Items = append(p.Items, other.Items...)
		p.Warnings = append(p.Warnings, other.Warnings...)
	}
	var warnings []string
	addWarn := func(msg string) {
		if msg != "" && !slices.Contains(warnings, msg) {
			warnings = append(warnings, msg)
		}
	}
	addWarn(s.Warning)
	if e != nil {
		addWarn(notify.Redact(e.Error()))
	} else {
		for _, i := range p.Items {
			s.CanGo[i.Tier] += i.Counted
			if i.Tier != "ask" {
				s.CanGo["up_to"] += i.UpTo
			}
		}
		for _, w := range p.Warnings {
			addWarn(w)
		}
	}
	s.Warning = strings.Join(warnings, ". ")
	return s
}
func get(c *cli.Ctx) (summary, error) {
	name := c.Text("name")
	if name == "" || name == c.Node.Name {
		return report(c, c.Node, c.Has("--scan")), nil
	}
	if _, e := c.Node.Find(name); e != nil {
		return summary{}, e
	}
	path := "/disk/show"
	if c.Has("--scan") {
		path += "?scan=1"
	}
	var s summary
	e := c.Node.JSON(c, name, "GET", path, nil, &s)
	if e != nil && !c.Has("--scan") {
		looks, _ := c.Node.Looks(c)
		if l := looks[name]; l.Part("disk", &s.Told) {
			s.Machine = name
			s.At = l.At
			s.Away = true
			return s, nil
		}
	}
	return s, e
}
func show(c *cli.Ctx) error {
	s, e := get(c)
	if e != nil {
		return e
	}
	if s.Overdue == "" && !s.Away {
		var freeze []string
		if m, err := c.Node.Settings().Machine(s.Machine); err == nil {
			freeze = config(m).Freeze
		}
		s.Overdue = overdueTold(s.Told, freeze, s.At)
	}
	data, _ := json.Marshal(s)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(data, &fields)
	for k, v := range fields {
		c.Set(k, v)
	}
	c.Say("%s at %s", s.Machine, s.At.Format(time.RFC3339))
	if s.Away {
		c.Say("Away. Showing the last report")
	}
	if s.Overdue != "" {
		c.Say("%s", s.Overdue)
	}
	for i, d := range s.Disks {
		extra := ""
		if i > 0 && d.Growth != nil && d.Growth.DaysLeft != nil {
			extra = fmt.Sprintf(", %.1f days to floor", *d.Growth.DaysLeft)
		}
		c.Say("%s  %.1f GB free of %.1f GB, %.1f GB reserved (%s)%s", d.Mount, float64(d.Free)/gb, float64(d.Total)/gb, float64(d.Reserved)/gb, d.Level, extra)
		for _, v := range d.Breakdown {
			c.Say("  %-24s %.1f GB", v.Name, float64(v.Bytes)/gb)
		}
		if d.Shared > 0 {
			c.Say("  Shared blocks counted twice %.1f GB", float64(d.Shared)/gb)
		}
		if len(d.Snapshots) > 0 {
			c.Say("  %d local snapshots", len(d.Snapshots))
		}
		if d.Partial {
			c.Say("  Partial scan")
		}
		for _, note := range d.Notes {
			c.Say("  %s", note)
		}
	}
	if s.Growth.Resized {
		c.Say("Disk size changed. Growth uses the new size")
	}
	if s.Growth.DaysLeft != nil {
		c.Say("%.1f days to the floor", *s.Growth.DaysLeft)
	}
	for _, g := range s.Growers {
		c.Say("%s grew %.1f GB", g.Name, float64(g.Delta)/gb)
	}
	if s.CanGo != nil {
		c.Say("Cleanup candidates %.1f GB safe, %.1f GB moderate, %.1f GB ask first", float64(s.CanGo["safe"])/gb, float64(s.CanGo["moderate"])/gb, float64(s.CanGo["ask"])/gb)
	}
	if s.Warning != "" {
		c.Say("%s", s.Warning)
	}
	return nil
}
func clean(c *cli.Ctx) error {
	o := Options{DryRun: c.Has("--dry-run"), Tier: c.Text("--tier"), Only: c.All("--only"), Yes: c.Has("--yes")}
	if o.Tier == "moderate" && !o.Yes {
		o.DryRun = true
		c.Attention()
		next := "lynk disk clean --tier moderate --yes"
		for _, name := range o.Only {
			if strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
				return errors.New("invalid category")
			}
			next += " --only " + name
		}
		c.Next(next, "Review the preview before removing moderate items", true)
	}
	if !o.DryRun {
		telemetry.Count(c.Node, "clean", nil)
	}
	if e := runClean(c, o, ""); e != nil {
		return e
	}
	if isRealHome(c.Node) && separateTmp() && (len(o.Only) == 0 || slices.ContainsFunc(o.Only, temporaryTarget) && slices.ContainsFunc(o.Only, func(s string) bool { return !temporaryTarget(s) })) {
		o.TmpOnly = true
		return runClean(c, o, "tmp_")
	}
	return nil
}
func temporaryTarget(target string) bool { return strings.HasPrefix(target, "tmp-") }
func separateTmp() bool {
	m := mountFor(mounts(), "/tmp")
	return m.path == "/tmp" && m.kind == "tmpfs"
}
func runClean(c *cli.Ctx, o Options, prefix string) error {
	p, e := BuildPlan(c, c.Node, o)
	if e != nil {
		return e
	}
	c.Set(prefix+"plan", p)
	if p.TmpOnly {
		c.Say("Temporary disk /tmp")
	}
	for _, i := range p.Items {
		c.Say("%s  %s  %.2f GB  %s  %s", i.Tier, i.Target, float64(i.Counted)/gb, notify.Redact(i.Path), i.Why)
	}
	r, e := RunPlan(c, c.Node, p, o)
	if e != nil {
		return e
	}
	c.Set(prefix+"result", r)
	for _, w := range r.Warnings {
		c.Say("%s", w)
		c.Attention()
	}
	if !o.DryRun {
		c.Say("Free space %.1f GB → %.1f GB", float64(r.FreeBefore)/gb, float64(r.FreeAfter)/gb)
	}
	return nil
}
func set(c *cli.Ctx) error {
	name := c.Text("name")
	if _, e := c.Node.Find(name); e != nil {
		return e
	}
	if name != c.Node.Name {
		looks, e := c.Node.Looks(c)
		if e != nil {
			return e
		}
		if _, ok := looks[name].Parts["disk"]; !ok {
			return &node.Problem{Code: "update_needed", Text: "Update LYNK on " + name + " before changing disk settings"}
		}
	}
	_, e := c.Node.Save(c, c.By, "Set disk policy on "+name, func(f settings.Files) (map[string]string, error) {
		m, e := f.Machine(name)
		if e != nil {
			return nil, e
		}
		d := config(m)
		if c.Has("--auto") {
			d.Auto = c.Text("--auto")
		}
		for opt, v := range map[string]*int{"--floor-gb": &d.FloorGB, "--warn-gb": &d.WarnGB, "--warm-days": &d.WarmDays} {
			if c.Has(opt) {
				*v = c.Int(opt)
			}
		}
		for opt, v := range map[string]*[]string{"--freeze": &d.Freeze, "--mount": &d.Mounts, "--keep": &m.Keep} {
			if c.Has(opt) {
				*v = slices.DeleteFunc(slices.Clone(c.All(opt)), func(s string) bool { return s == "" })
			}
		}
		for _, k := range m.Keep {
			if !ValidKeep(k) {
				return nil, errors.New("unknown keep item")
			}
		}
		if c.Has("--all-images") {
			m.AllImages = c.Text("--all-images") == "yes"
		}
		if m.Disk != nil || c.Has("--auto") || c.Has("--floor-gb") || c.Has("--warn-gb") || c.Has("--warm-days") || c.Has("--freeze") || c.Has("--mount") {
			m.Disk = &d
		}
		return map[string]string{"machines/" + name + ".yaml": settings.Encode(m)}, nil
	})
	if e == nil {
		c.Say("Saved disk settings for %s", name)
	}
	return e
}
func fix(c *cli.Ctx) error {
	name := c.Text("name")
	if _, e := c.Node.Find(name); e != nil {
		return e
	}
	if name != c.Node.Name {
		return c.Remote(name, "disk", "fix", name)
	}
	st := load[State](c.Node, "state.json")
	key := "disk/" + name + "/manual"
	run := time.Now().UTC().Format(time.RFC3339Nano)
	for _, kind := range []string{"home", "tmp", "data"} {
		if ep := st.Episodes[kind]; ep != "" {
			key = "disk/" + name + "/" + kind
			run = ep
			break
		}
	}
	return notify.FixCommand(c, notify.Trouble{Key: key, Run: run, Title: "Check disk use on " + name, Show: "lynk disk show " + name, Do: "fix", Rules: rules})
}
