// Package disk accounts for local storage and plans bounded cleanup passes.
package disk

import (
	"context"
	"encoding/json"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

const day = 24 * time.Hour
const gb = 1_000_000_000

type Options struct {
	DryRun, Yes, Auto, TmpOnly bool
	Tier, Level                string
	Only                       []string
}
type Item struct {
	Target  string `json:"target"`
	Path    string `json:"path,omitempty"`
	Tier    string `json:"tier"`
	Why     string `json:"why"`
	Counted int64  `json:"counted"`
	AtLeast int64  `json:"at_least"`
	UpTo    int64  `json:"up_to"`
	remove  func(context.Context) error
}
type Plan struct {
	Items    []Item   `json:"items"`
	Warnings []string `json:"warnings,omitempty"`
	Level    string   `json:"level"`
	TmpOnly  bool     `json:"tmp_only,omitempty"`
}
type Result struct {
	FreeBefore int64    `json:"free_before"`
	FreeAfter  int64    `json:"free_after"`
	Done       int      `json:"done"`
	Warnings   []string `json:"warnings,omitempty"`
}
type Category struct {
	Name     string `json:"category"`
	Bytes    int64  `json:"bytes"`
	AtLeast  int64  `json:"at_least,omitempty"`
	UpTo     int64  `json:"up_to,omitempty"`
	Apparent int64  `json:"apparent,omitempty"`
}
type DiskInfo struct {
	Mount     string     `json:"mount"`
	Total     int64      `json:"total"`
	Free      int64      `json:"free"`
	Reserved  int64      `json:"reserved"`
	Used      int64      `json:"used"`
	Level     string     `json:"level"`
	Breakdown []Category `json:"breakdown,omitempty"`
	Shared    int64      `json:"shared,omitempty"`
	Unseen    int64      `json:"unseen,omitempty"`
	Snapshots []string   `json:"snapshots,omitempty"`
	Partial   bool       `json:"partial,omitempty"`
	Notes     []string   `json:"notes,omitempty"`
	Growth    *Growth    `json:"growth,omitempty"`
}
type Growth struct {
	D1       *int64   `json:"d1,omitempty"`
	D7       *int64   `json:"d7,omitempty"`
	D28      *int64   `json:"d28,omitempty"`
	DaysLeft *float64 `json:"days_left"`
	Resized  bool     `json:"resized,omitempty"`
}
type Grower struct {
	Name  string `json:"category"`
	Delta int64  `json:"delta"`
}
type Told struct {
	Disks     []DiskInfo `json:"disks"`
	Breakdown []Category `json:"breakdown,omitempty"`
	Daily     []int64    `json:"daily,omitempty"`
	Growers   []Grower   `json:"growers,omitempty"`
	Growth    Growth     `json:"growth"`
	Looked    time.Time  `json:"looked,omitempty"`
	Last      time.Time  `json:"last"`
	Next      time.Time  `json:"next"`
	Warning   string     `json:"warning,omitempty"`
}
type Provider func(context.Context, *node.Node, Options, func(Item, func(context.Context) error)) error

var providers []Provider

// Register is called during module setup. Providers recheck their own resources before removal.
func Register(p Provider) { providers = append(providers, p) }

var SavedEnv func(context.Context, *node.Node, string, string) bool
var Idle func(ctx context.Context, n *node.Node, offer func(kind, root, label string, do func() error)) error

func ValidKeep(k string) bool {
	return strings.Contains(k, "/") && (filepath.IsAbs(k) || filepath.IsLocal(k)) || slices.Contains(strings.Fields("all servers databases docker images go pnpm uv xcrun xcode"), k)
}
func within(p, root string) bool { return root == "/" || p == root || strings.HasPrefix(p, root+"/") }
func keepPath(home, k string) string {
	if filepath.IsAbs(k) {
		return filepath.Clean(k)
	}
	return filepath.Join(home, strings.TrimPrefix(k, "~/"))
}
func KeptPath(home, p string, keep []string) bool {
	p = filepath.Clean(p)
	for _, k := range keep {
		if k == "all" {
			return true
		}
		if strings.Contains(k, "/") {
			q := keepPath(home, k)
			if within(p, q) || within(q, p) {
				return true
			}
		}
	}
	return false
}
func diskKind(i int, mount string) string {
	switch {
	case i == 0:
		return "home"
	case mount == "/tmp":
		return "tmpfs"
	default:
		return "data"
	}
}
func RegrowthDays(kind string) float64 {
	if kind == "data" {
		return 14
	}
	return 7
}
func roundGrowth(g *Growth) {
	for _, p := range []**int64{&g.D1, &g.D7, &g.D28} {
		if *p != nil {
			v := rounded(**p)
			*p = &v
		}
	}
	if g.DaysLeft != nil {
		days := math.Round(*g.DaysLeft*10) / 10
		g.DaysLeft = &days
	}
}
func rounded(v int64) int64 { return (v/1e8 + (v%1e8)/5e7) * 1e8 }
func RoundTold(t Told) Told {
	t.Disks = slices.Clone(t.Disks[:min(len(t.Disks), 12)])
	for i := range t.Disks {
		d := &t.Disks[i]
		d.Breakdown = nil
		d.Notes = nil
		d.Snapshots = nil
		for _, p := range []*int64{&d.Total, &d.Used, &d.Free, &d.Reserved, &d.Shared, &d.Unseen} {
			*p = rounded(*p)
		}
		if d.Growth != nil {
			g := *d.Growth
			roundGrowth(&g)
			d.Growth = &g
		}
	}
	t.Breakdown = slices.Clone(t.Breakdown[:min(12, len(t.Breakdown))])
	for i, c := range t.Breakdown {
		t.Breakdown[i] = Category{Name: c.Name, Bytes: rounded(c.Bytes)}
	}
	t.Growers = slices.Clone(t.Growers[:min(5, len(t.Growers))])
	for i := range t.Growers {
		t.Growers[i].Delta = rounded(t.Growers[i].Delta)
	}
	t.Daily = slices.Clone(t.Daily[max(0, len(t.Daily)-28):])
	for i := range t.Daily {
		t.Daily[i] = rounded(t.Daily[i])
	}
	roundGrowth(&t.Growth)
	for {
		b, _ := json.Marshal(t)
		if len(b) < 4000 {
			return t
		}
		switch {
		case slices.ContainsFunc(t.Disks, func(d DiskInfo) bool { return d.Growth != nil }):
			for i := len(t.Disks) - 1; i >= 0; i-- {
				if t.Disks[i].Growth != nil {
					t.Disks[i].Growth = nil
					break
				}
			}
		case len(t.Disks) > 1:
			t.Disks = t.Disks[:len(t.Disks)-1]
		case len(t.Breakdown) > 0:
			t.Breakdown = t.Breakdown[:len(t.Breakdown)-1]
		case len(t.Growers) > 0:
			t.Growers = t.Growers[:len(t.Growers)-1]
		case t.Warning != "":
			t.Warning = ""
		default:
			t.Disks = nil
		}
	}
}

type Thresholds struct {
	Watch, Tight, Floor int64
	Level               string
	WarmDays            int
	Moderate            bool
}

func config(m settings.Machine) settings.Disk {
	if m.Disk != nil {
		return *m.Disk
	}
	return settings.Disk{}
}
func Policy(m settings.Machine, total, available int64, kind string) Thresholds {
	d := config(m)
	p := Thresholds{Watch: total * 15 / 100, Tight: total / 10, Floor: total / 20, Level: "fine"}
	switch kind {
	case "tmpfs":
		p.Watch = total * 3 / 10
		p.Tight = total / 5
		p.Floor = total / 10
	case "data":
		p.Watch = min(150*gb, total*15/100)
		p.Tight = min(100*gb, total/10)
		p.Floor = min(50*gb, total/20)
	default:
		if total >= 200*gb {
			p.Watch = min(100*gb, max(60*gb, p.Watch))
			p.Tight = min(60*gb, max(40*gb, p.Tight))
			p.Floor = min(30*gb, max(20*gb, p.Floor))
		}
		if d.FloorGB > 0 {
			p.Floor = min(total/2, int64(d.FloorGB)*gb)
		}
		if d.WarnGB > 0 {
			p.Watch = min(total, int64(d.WarnGB)*gb)
			p.Tight = max(p.Floor, p.Watch)
		}
		p.Watch = max(p.Floor, p.Watch)
		p.Tight = max(p.Floor, min(p.Watch, p.Tight))
	}
	switch {
	case total <= 0:
		p.Level = "unknown"
	case available <= p.Floor:
		p.Level = "emergency"
	case available <= p.Tight:
		p.Level = "tight"
	case available <= p.Watch:
		p.Level = "watch"
	}
	p.WarmDays = warmDays(d, p.Level)
	p.Moderate = p.Level == "emergency" && kind != "data" && kind != "tmpfs" && m.Person == "" && d.Auto != "off"
	return p
}
func warmDays(d settings.Disk, level string) int {
	if d.WarmDays > 0 {
		return d.WarmDays
	}
	return pressure(level, 7, 5, 1)
}
func pressure(level string, r, t, e int) int {
	switch level {
	case "emergency":
		return e
	case "tight":
		return t
	}
	return r
}
