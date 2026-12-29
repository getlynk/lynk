// Package machine is about the computers: what each can do, where work goes, setting one up and keeping it well.
package machine

import (
	"context"
	"errors"
	"fmt"
	"github.com/getlynk/lynk/internal/settings"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/t3"
)

// Facts is the part "machine" of a look. All of it is detected.
type Facts struct {
	OS        string           `json:"os"`     // linux or darwin
	System    string           `json:"system"` // "Debian 12", "macOS 26.1"
	Arch      string           `json:"arch"`
	Model     string           `json:"model,omitempty"`
	Processor string           `json:"processor,omitempty"`
	LidClosed bool             `json:"lid_closed"`
	Cores     int              `json:"cores"`
	Memory    int64            `json:"memory"`
	MemFree   int64            `json:"mem_free"` // what new work can have
	Disk      int64            `json:"disk"`
	DiskFree  int64            `json:"disk_free"`
	Busy      float64          `json:"busy"`      // 0 to 1
	Battery   bool             `json:"battery"`   // it has one
	Unplugged bool             `json:"unplugged"` // and runs on it now
	Awake     bool             `json:"awake"`     // it is set not to sleep
	Since     time.Time        `json:"since"`
	Tools     map[string]Tool  `json:"tools"` // docker, git, gh, tailscale, xcode, simulators, android, claude, codex …
	T3        t3.Status        `json:"t3"`
	Groups    map[string]Fits  `json:"groups"` // for every one of settings.Groups
	Threads   []t3.Running     `json:"threads"`
	Programs  []Program        `json:"programs"` // what takes most memory
	Checks    map[string]Check `json:"checks"`
	Steps     checklist        `json:"steps,omitempty"`
	Problems  []Problem        `json:"problems"` // what the doctor found
}

type Tool struct {
	OK      bool   `json:"ok"`
	Version string `json:"version,omitempty"`
	Why     string `json:"why,omitempty"` // and what to do
}

// Fits says whether a machine is used for a group, and why.
type Fits struct {
	Set string `json:"set"` // auto, allow, prefer or deny
	Can bool   `json:"can"` // the tools are there
	Use bool   `json:"use"`
	Why string `json:"why"`
}

type Program struct {
	Name   string  `json:"name"`
	Memory int64   `json:"memory"`
	Busy   float64 `json:"busy"`
}

type Check struct {
	OK   bool      `json:"ok"`
	Last time.Time `json:"last"`
	Text string    `json:"text,omitempty"`
}
type Problem struct {
	What string `json:"what"`
	Do   string `json:"do"`            // plain words
	Fix  bool   `json:"fix,omitempty"` // `lynk machine doctor` can do it
}

// Need is what a piece of work asks of a machine.
type Need struct {
	Group  string
	Memory int64 // bytes it will roughly take
	Disk   int64
	Free   float64           // cores that must be idle now
	Taken  map[string]int64  // memory promised a moment ago, which the reports don't show yet
	Only   string            // the person said where: only checked
	Unfit  map[string]string // machines that can't take it, and why
	Not    []string          // for example where it is now
}

type Choice struct {
	Machine string   `json:"machine"`
	Why     string   `json:"why"`
	Others  []Option `json:"others"` // every other machine, and why not
}
type Option struct {
	Machine string `json:"machine"`
	Use     bool   `json:"use"`
	Why     string `json:"why"`
}

func groups(m settings.Machine, f Facts) map[string]Fits {
	out := map[string]Fits{}
	for _, g := range settings.Groups {
		a := Fits{Set: m.Groups[g], Can: true}
		if a.Set == "" {
			a.Set = "auto"
		}
		need := map[string][]string{"sites": {"docker"}, "databases": {"docker"}, "runners": {"docker"}, "ios": {"xcode", "simulators"}, "android": {"android"}}[g]
		if g == "runners" && f.OS == "darwin" {
			need = nil // Mac jobs need no Docker
		}
		for _, k := range need {
			if !f.Tools[k].OK {
				a.Can = false
				a.Why = "needs " + k + ". " + f.Tools[k].Why
				break
			}
		}
		switch {
		case a.Set == "deny":
			a.Why = "turned off here"
		case !a.Can:
		case g == "runners" && f.Unplugged:
			a.Why = "on battery"
		case a.Set == "auto" && !m.AlwaysOn && g != "ios" && g != "android":
			a.Why = "not always on. To use it: lynk machine set " + m.Name + " --group " + g + "=allow"
		default:
			a.Use = true
			a.Why = map[string]string{"prefer": "preferred when room is close", "allow": "allowed here", "auto": "tools ready"}[a.Set]
			if a.Set == "auto" && m.AlwaysOn {
				a.Why += " and always on"
			}
		}
		out[g] = a
	}
	return out
}
func networkReady(ms []settings.Machine, hub string) error {
	if len(ms) < 2 {
		var first settings.Machine
		for _, m := range ms {
			if m.Name == hub {
				first = m
			}
		}
		return errors.New("sites and crons need a second machine. On another computer run: " + Installer(first.Host))
	}
	if !slices.ContainsFunc(ms, func(m settings.Machine) bool { return m.AlwaysOn }) {
		return node.Fix("always_on_needed", "sites and crons need an always-on machine", "lynk machine set NAME --always-on yes", false)
	}
	return nil
}

// Place measures headroom after the requested work, with no permanent order among peers.
func Place(ctx context.Context, n *node.Node, need Need) (Choice, error) {
	ms := n.Settings().Machines()
	if need.Group == "sites" || need.Group == "crons" {
		if e := networkReady(ms, n.Settings().Network().Hub); e != nil {
			return Choice{}, e
		}
	}
	if need.Only != "" {
		if _, e := n.Find(need.Only); e != nil {
			return Choice{}, e
		}
	}
	if need.Group != "" && !slices.Contains(settings.Groups, need.Group) {
		return Choice{}, fmt.Errorf("unknown group %q", need.Group)
	}
	looks, e := n.Looks(ctx)
	if e != nil {
		return Choice{}, e
	}
	return choose(ms, looks, need)
}
func choose(ms []settings.Machine, looks map[string]node.Look, need Need) (Choice, error) {
	var c Choice
	type candidate struct {
		index  int
		score  float64
		prefer bool
	}
	var pool []candidate
	best := 0.0
	for _, m := range ms {
		l, ok := looks[m.Name]
		var f Facts
		o := Option{Machine: m.Name}
		switch {
		case need.Only != "" && need.Only != m.Name:
			o.Why = "another machine was requested"
		case slices.Contains(need.Not, m.Name):
			o.Why = "excluded for this job"
		case need.Unfit[m.Name] != "":
			o.Why = need.Unfit[m.Name]
		case !ok || l.Away:
			o.Why = "away"
		case !l.Part("machine", &f):
			o.Why = "waiting for a report"
		default:
			a := groups(m, f)[need.Group]
			f.MemFree -= need.Taken[m.Name]
			switch {
			case need.Group != "" && !a.Use:
				o.Why = a.Why
			case f.MemFree < need.Memory:
				o.Why = "too little free memory"
			case f.DiskFree < need.Disk:
				o.Why = "too little disk space"
			case float64(f.Cores)*(1-f.Busy) < need.Free:
				o.Why = "too busy"
			default:
				cpu := float64(f.Cores) * (1 - f.Busy)
				mem, disk := float64(f.MemFree-need.Memory)/1e9, float64(f.DiskFree-need.Disk)/1e9
				score := math.Cbrt((1 + mem) * (1 + disk) * (1 + max(0, cpu)))
				best = max(best, score)
				pool = append(pool, candidate{len(c.Others), score, a.Set == "prefer"})
				o.Use = true
				o.Why = fmt.Sprintf("%.1f GB memory, %.1f GB disk and %.1f cores free after placement", mem, disk, cpu)
			}
		}
		c.Others = append(c.Others, o)
	}
	if len(pool) == 0 {
		var reasons []string
		for _, o := range c.Others {
			reasons = append(reasons, o.Machine+": "+o.Why)
		}
		return c, fmt.Errorf("no machine fits %s. %s", need.Group, strings.Join(reasons, ", "))
	}
	rand.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
	var winner candidate
	for _, v := range pool {
		if v.score < best*.9 {
			continue
		}
		if v.prefer && !winner.prefer || v.prefer == winner.prefer && v.score > winner.score {
			winner = v
		}
	}
	w := c.Others[winner.index]
	c.Machine, c.Why = w.Machine, w.Why
	if winner.prefer {
		c.Why += " (preferred)"
	}
	c.Others = slices.Delete(c.Others, winner.index, winner.index+1)
	return c, nil
}
