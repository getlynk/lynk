package disk

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/settings"
)

const rules = "Use lynk disk show and lynk disk clean --dry-run. Never delete by hand. Never touch ask items without explicit user approval. Check active T3 threads before proposing any worktree. Never restart services."
const slowInterval = 6 * time.Hour

var diskBusy = ioBusy

type State struct {
	Tried      time.Time         `json:"tried"`
	Next       time.Time         `json:"next"`
	WakeAt     time.Time         `json:"wake_at"`
	Poll       time.Time         `json:"poll"`
	Looked     time.Time         `json:"looked,omitempty"`
	Fast       bool              `json:"fast,omitempty"`
	Last       time.Time         `json:"last"`
	Backoff    time.Time         `json:"backoff"`
	TmpBackoff time.Time         `json:"tmp_backoff"`
	Level      string            `json:"level"`
	TmpLevel   string            `json:"tmp_level"`
	DataLevels map[string]string `json:"data_levels,omitempty"`
	Episodes   map[string]string `json:"episodes,omitempty"`
	Warning    string            `json:"warning,omitempty"`
	Freeze     []string          `json:"-"`
	Busy       bool              `json:"-"`
}

func frozen(specs []string, now time.Time) bool {
	for _, s := range specs {
		start, end, loc, e := settings.ParseFreeze(s)
		if e != nil {
			return true
		}
		t := now.In(loc)
		v := t.Hour()*60 + t.Minute()
		if start < end && v >= start && v < end || start > end && (v >= start || v < end) {
			return true
		}
	}
	return false
}
func three(now time.Time) time.Time {
	return time.Date(now.Year(), now.Month(), now.Day(), 3, 0, 0, 0, now.Location())
}
func nextThree(now time.Time) time.Time {
	t := three(now)
	if !now.Before(t) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}
func Due(st State, now time.Time, onMains bool, batteryPct int, pressureLevel string) (bool, bool, string) {
	now = now.Round(0)
	if frozen(st.Freeze, now) {
		return false, false, "freeze"
	}
	urgent := false
	urgentReason := ""
	if pressureLevel == "tight" || pressureLevel == "emergency" {
		switch {
		case now.Before(st.Backoff):
			urgentReason = "backoff"
		case !onMains && batteryPct <= 30:
			urgentReason = "battery"
		default:
			urgent = true
		}
	}
	night := false
	nightReason := ""
	switch {
	case !onMains:
		nightReason = "battery"
	case st.Busy:
		nightReason = "busy"
	default:
		due := st.Next
		if due.IsZero() || due.After(now.Add(day)) {
			due = nextThree(now)
		}
		if now.Before(due) || !st.Tried.Before(due) || !st.Tried.Before(three(now)) {
			nightReason = "already scheduled"
		} else if !st.WakeAt.IsZero() && now.Sub(st.WakeAt) < 15*time.Minute {
			nightReason = "waking"
		} else {
			night = true
		}
	}
	switch {
	case night && urgent:
		return true, true, "nightly+pressure"
	case night:
		return true, false, "nightly"
	case urgent:
		return false, true, "pressure"
	case urgentReason != "":
		return false, false, urgentReason
	default:
		return false, false, nightReason
	}
}
func load[T any](n *node.Node, file string) (v T) {
	data, _ := os.ReadFile(n.State("disk", file))
	_ = json.Unmarshal(data, &v)
	return
}
func held(level string, t Thresholds, free int64) string {
	if t.Level == "unknown" {
		return t.Level
	}
	if level == "emergency" && free <= t.Floor+t.Floor/10 {
		return "emergency"
	}
	if level == "tight" && free <= t.Tight+t.Tight/10 && t.Level != "emergency" {
		return "tight"
	}
	if level == "watch" && free <= t.Watch+t.Watch/10 && t.Level == "fine" {
		return "watch"
	}
	return t.Level
}
func applyCachedBreakdown(n *node.Node, d *DiskInfo) {
	cached := load[ScanSnapshot](n, "scan.json")
	if len(cached.Breakdown) == 0 {
		return
	}
	sum := int64(0)
	for _, c := range cached.Breakdown {
		if c.Name != "cannot-look-inside" {
			sum += c.Bytes
			d.Breakdown = append(d.Breakdown, c)
		}
	}
	d.Unseen = max(0, d.Used-sum)
	d.Shared = max(0, sum-d.Used)
	if d.Unseen > 0 {
		d.Breakdown = append(d.Breakdown, Category{Name: "cannot-look-inside", Bytes: d.Unseen})
	}
}
func lookDue(st State, now time.Time) bool {
	now = now.Round(0)
	if st.Fast || st.Looked.IsZero() || now.Before(st.Looked) || now.Sub(st.Looked) >= slowInterval-time.Minute {
		return true
	}
	night, _, _ := Due(st, now, true, 100, "fine")
	return night
}
func needsFast(ds []DiskInfo) bool {
	for i, d := range ds {
		if d.Level != "fine" {
			return true
		}
		if kind := diskKind(i, d.Mount); kind != "tmpfs" && d.Growth != nil && d.Growth.DaysLeft != nil && *d.Growth.DaysLeft < RegrowthDays(kind) {
			return true
		}
	}
	return false
}
func overdue(st State, now time.Time) string {
	last := st.Looked
	if last.IsZero() {
		last = st.Poll
	}
	limit := slowInterval + 2*time.Hour
	if st.Fast {
		limit = 2 * time.Hour
	}
	if !last.IsZero() && now.Sub(last) > limit {
		return "Background disk checks are overdue (last check " + last.Format(time.RFC3339) + ")"
	}
	if scanBusy.Load() && !last.IsZero() && now.Sub(last) > scanTimeout {
		return "Background disk checks are overdue (a folder scan is blocked)"
	}
	if last.IsZero() && !st.Next.IsZero() && now.Sub(st.Next) > 2*time.Hour && !frozen(st.Freeze, now) {
		return "Background disk checks are overdue (scheduled check was due " + st.Next.Format(time.RFC3339) + ")"
	}
	return ""
}
func overdueTold(t Told, freeze []string, now time.Time) string {
	return overdue(State{Looked: t.Looked, Next: t.Next, Fast: needsFast(t.Disks), Freeze: freeze}, now)
}
func summarize(n *node.Node, st State, now time.Time, ds []DiskInfo) Told {
	looked := st.Looked
	if looked.IsZero() {
		looked = st.Poll
	}
	t := Told{Disks: ds, Looked: looked, Last: st.Last, Next: st.Next, Warning: st.Warning}
	if len(ds) == 0 {
		return t
	}
	all := history(n)
	m := n.Me()
	for i := range ds {
		kind := diskKind(i, ds[i].Mount)
		if kind == "tmpfs" {
			continue
		}
		g, pts := trendsFrom(all, m, ds[i], kind, now)
		if i == 0 {
			t.Growth, t.Daily = g, pts
		}
		if g.D1 != nil || g.D7 != nil || g.D28 != nil || g.DaysLeft != nil || g.Resized {
			gc := g
			ds[i].Growth = &gc
		}
	}
	if ds[0].Breakdown == nil {
		applyCachedBreakdown(n, &ds[0])
	}
	t.Breakdown = ds[0].Breakdown
	t.Growers = load[[]Grower](n, "growers.json")
	return t
}
func applyLevels(m settings.Machine, st *State, ds []DiskInfo) {
	if len(ds) == 0 {
		return
	}
	home := &ds[0]
	st.Level = held(st.Level, Policy(m, home.Total, home.Free, "home"), home.Free)
	home.Level = st.Level
	prevTmp := st.TmpLevel
	st.TmpLevel = ""
	if st.DataLevels == nil {
		st.DataLevels = map[string]string{}
	}
	seenData := map[string]bool{}
	for i := range ds {
		if i == 0 {
			continue
		}
		if ds[i].Mount == "/tmp" {
			st.TmpLevel = held(prevTmp, Policy(m, ds[i].Total, ds[i].Free, "tmpfs"), ds[i].Free)
			ds[i].Level = st.TmpLevel
			continue
		}
		lvl := held(st.DataLevels[ds[i].Mount], Policy(m, ds[i].Total, ds[i].Free, "data"), ds[i].Free)
		st.DataLevels[ds[i].Mount] = lvl
		ds[i].Level = lvl
		seenData[ds[i].Mount] = true
	}
	for mount := range st.DataLevels {
		if !seenData[mount] {
			delete(st.DataLevels, mount)
		}
	}
}

type watcher struct {
	ready bool
	rev   string
	st    State
}

func (w *watcher) check(ctx context.Context, d *node.Daemon) error {
	n := d.Node
	now := time.Now().Round(0)
	s := n.Settings()
	m := n.Me()
	cfg := config(m)
	st := w.st
	if !w.ready {
		st = load[State](n, "state.json")
	}
	if st.Next.IsZero() || st.Next.After(now.Add(day)) {
		st.Next = nextThree(now)
	}
	if !st.Poll.IsZero() && (now.Sub(st.Poll) > 2*time.Hour || now.Before(st.Poll)) {
		st.WakeAt = now
	}
	st.Poll = now
	st.Freeze = cfg.Freeze
	st.Busy = false
	if w.ready && w.rev == s.Rev && !lookDue(st, now) {
		w.st = st
		return nil
	}
	st.Busy = diskBusy()
	ds := inventory(n, mounts())
	if len(ds) == 0 {
		w.st = st
		w.rev = s.Rev
		w.ready = true
		return nil
	}
	_ = record(n, now, ds, "")
	applyLevels(m, &st, ds)
	if st.Level != "emergency" {
		ensureReserve(n)
	}
	st.Looked = now
	t := summarize(n, st, now, ds)
	st.Fast = needsFast(ds)
	homePressure := st.Level
	if days := t.Growth.DaysLeft; days != nil && *days < 7 && homePressure != "emergency" {
		homePressure = "tight"
	}
	mains, pct := power(ctx)
	night, homeUrgent, _ := Due(st, now, mains, pct, homePressure)
	tmpUrgent := !frozen(st.Freeze, now) && (st.TmpLevel == "tight" || st.TmpLevel == "emergency") && !now.Before(st.TmpBackoff) && (mains || pct > 30)
	prevTried := st.Tried
	if night {
		st.Tried = now
		st.Next = nextThree(now)
	}
	if homeUrgent {
		st.Backoff = now.Add(30 * time.Minute)
	}
	if tmpUrgent {
		st.TmpBackoff = now.Add(30 * time.Minute)
	}
	save := func() error { return node.WriteJSON(n.State("disk", "state.json"), st) }
	_ = save()
	t.Next = st.Next
	_ = d.Tell("disk", RoundTold(t))
	if isRealHome(n) && (night || homeUrgent || tmpUrgent) {
		st.Warning = ""
		var warnings []string
		addWarn := func(msg string) {
			if msg != "" && !slices.Contains(warnings, msg) {
				warnings = append(warnings, msg)
			}
		}
		if cfg.Auto != "off" && !slices.Contains(m.Keep, "all") {
			if night || homeUrgent {
				o := Options{Auto: true, Level: homePressure}
				p, e := BuildPlan(ctx, n, o)
				if e != nil {
					if prob := node.Explain(e); prob != nil && prob.Code == "disk_busy" && night {
						st.Tried = prevTried
					}
					addWarn(e.Error())
				} else {
					r, e := RunPlan(ctx, n, p, o)
					if e != nil {
						addWarn(e.Error())
					} else {
						st.Last = now
						for _, w := range r.Warnings {
							addWarn(w)
						}
						if homeUrgent && r.FreeAfter-r.FreeBefore < gb {
							st.Backoff = now.Add(4 * time.Hour)
							addWarn("Cleanup freed less than 1 GB. Waiting four hours")
						}
					}
				}
			}
			if (night || tmpUrgent) && separateTmp() {
				tmpOpts := Options{Auto: true, Level: st.TmpLevel, TmpOnly: true}
				tmpPlan, e := BuildPlan(ctx, n, tmpOpts)
				if e != nil {
					if prob := node.Explain(e); prob != nil && prob.Code == "disk_busy" && night {
						st.Tried = prevTried
					}
					addWarn(e.Error())
				} else {
					tmpResult, e := RunPlan(ctx, n, tmpPlan, tmpOpts)
					if e != nil {
						addWarn(e.Error())
					} else {
						st.Last = now
						for _, w := range tmpResult.Warnings {
							addWarn(w)
						}
						if tmpUrgent && tmpResult.FreeAfter-tmpResult.FreeBefore < 100e6 {
							st.TmpBackoff = now.Add(4 * time.Hour)
							addWarn("Temporary cleanup freed less than 100 MB. Waiting four hours")
						}
					}
				}
			}
		}
		ds = inventory(n, mounts())
		if night && !frozen(st.Freeze, time.Now()) {
			applyLevels(m, &st, ds)
			if len(warnings) > 0 {
				st.Warning = warnings[0]
			}
			t = summarize(n, st, now, ds)
			st.Fast = needsFast(ds)
			_ = save()
			_ = d.Tell("disk", RoundTold(t))
			w.st = st
			w.rev = s.Rev
			w.ready = true
			scanDS := Scan(ctx, n)
			if len(scanDS) > 0 && !scanDS[0].Partial {
				snap := ScanSnapshot{At: now, Breakdown: scanDS[0].Breakdown}
				if prev := load[ScanSnapshot](n, "scan.json"); !prev.At.IsZero() {
					_ = node.WriteJSON(n.State("disk", "growers.json"), TopGrowers(prev, snap))
				}
				_ = node.WriteJSON(n.State("disk", "scan.json"), snap)
				ds = scanDS
			} else {
				for _, note := range func() []string {
					if len(scanDS) > 0 {
						return scanDS[0].Notes
					}
					return nil
				}() {
					if note == "Scan timed out" || note == "Previous scan is still blocked" {
						addWarn(note)
					}
				}
			}
		}
		applyLevels(m, &st, ds)
		if len(warnings) > 0 {
			st.Warning = warnings[0]
		}
		t = summarize(n, st, now, ds)
		st.Fast = needsFast(ds)
		_ = save()
		_ = d.Tell("disk", RoundTold(t))
	}
	if len(ds) == 0 {
		w.st = st
		w.rev = s.Rev
		w.ready = true
		return nil
	}
	type alert struct {
		active bool
		title  string
		log    string
	}
	alerts := map[string]alert{
		"home": {},
		"tmp":  {},
		"data": {},
	}
	for i, disk := range ds {
		if disk.Level != "emergency" {
			continue
		}
		msg := fmt.Sprintf("%.1f GB free of %.1f GB on %s. %s", float64(disk.Free)/gb, float64(disk.Total)/gb, disk.Mount, st.Warning)
		switch {
		case disk.Mount == "/tmp":
			alerts["tmp"] = alert{true, "Temporary folder is nearly full on " + n.Name, msg}
		case i == 0:
			alerts["home"] = alert{true, "Disk is almost full on " + n.Name, msg}
		default:
			if !alerts["data"].active {
				alerts["data"] = alert{true, "Data disk " + disk.Mount + " is almost full on " + n.Name, msg}
			}
		}
	}
	if st.Episodes == nil {
		st.Episodes = map[string]string{}
	}
	episodesChanged := false
	for _, kind := range []string{"home", "tmp", "data"} {
		a := alerts[kind]
		key := "disk/" + n.Name + "/" + kind
		if !a.active {
			if _, ok := st.Episodes[kind]; ok {
				delete(st.Episodes, kind)
				episodesChanged = true
			}
			_ = notify.Solved(ctx, n, key)
			continue
		}
		ep := st.Episodes[kind]
		if ep == "" {
			ep = now.UTC().Format(time.RFC3339Nano)
			st.Episodes[kind] = ep
			episodesChanged = true
		}
		_ = notify.Report(ctx, n, notify.Trouble{
			Key: key, Run: ep, Do: "tell", Rules: rules, Title: a.title, Show: "lynk disk show " + n.Name, Log: a.log,
		})
	}
	if episodesChanged {
		_ = save()
	}
	w.st = st
	w.rev = s.Rev
	w.ready = true
	return nil
}
func Start(d *node.Daemon) {
	w := &watcher{}
	d.Mux.HandleFunc("GET /disk/show", func(w http.ResponseWriter, r *http.Request) {
		node.Reply(w, report(r.Context(), d.Node, r.URL.Query().Get("scan") == "1"))
	})
	d.Every("disk", time.Hour, func(ctx context.Context) error { return w.check(ctx, d) })
}
