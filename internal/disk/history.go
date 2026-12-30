package disk

import (
	"bytes"
	"cmp"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

type Sample struct {
	At        time.Time `json:"at"`
	Total     int64     `json:"total"`
	Available int64     `json:"available"`
	Used      int64     `json:"used"`
	Marker    string    `json:"marker,omitempty"`
	Mount     string    `json:"mount,omitempty"`
}
type ScanSnapshot struct {
	At        time.Time  `json:"at"`
	Breakdown []Category `json:"breakdown"`
}

func TopGrowers(prev, curr ScanSnapshot) []Grower {
	old := map[string]int64{}
	for _, c := range prev.Breakdown {
		old[c.Name] = c.Bytes
	}
	var out []Grower
	for _, c := range curr.Breakdown {
		if delta := c.Bytes - old[c.Name]; delta > 0 && c.Name != "cannot-look-inside" {
			out = append(out, Grower{c.Name, delta})
		}
	}
	slices.SortFunc(out, func(a, b Grower) int {
		if a.Delta == b.Delta {
			return strings.Compare(a.Name, b.Name)
		}
		return cmp.Compare(b.Delta, a.Delta)
	})
	return out[:min(len(out), 5)]
}
func ComputeGrowth(samples []Sample, now time.Time, floor int64) Growth {
	var g Growth
	var s []Sample
	for _, v := range samples {
		if v.At.After(now) || v.Marker != "" {
			continue
		}
		if len(s) > 0 && s[len(s)-1].Total != v.Total {
			g.Resized = true
			s = nil
		}
		s = append(s, v)
	}
	if len(s) < 5 {
		return g
	}
	last := s[len(s)-1]
	median := func(a []Sample) int64 { v := []int64{a[0].Used, a[1].Used, a[2].Used}; slices.Sort(v); return v[1] }
	end := median(s[len(s)-3:])
	endAt := s[len(s)-2].At
	start := func(d time.Duration) []Sample {
		cut := now.Add(-d)
		i, _ := slices.BinarySearchFunc(s, cut, func(a Sample, b time.Time) int { return a.At.Compare(b) })
		if i > 0 && (i == len(s) || s[i].At.Sub(cut) > time.Hour) && cut.Sub(s[i-1].At) <= slowInterval {
			i--
		}
		return s[i:]
	}
	rate := func(days int) *int64 {
		window := start(time.Duration(days) * day)
		if len(window) < 5 {
			return nil
		}
		span := last.At.Sub(window[0].At)
		if span < time.Duration(days)*day-time.Hour && days != 7 || span < day-time.Hour {
			return nil
		}
		dt := endAt.Sub(window[1].At)
		if dt <= 0 {
			return nil
		}
		v := int64(float64(end-median(window)) * float64(day) / float64(dt))
		return &v
	}
	g.D1 = rate(1)
	g.D7 = rate(7)
	g.D28 = rate(28)
	if last.At.Sub(s[0].At) < 3*day {
		return g
	}
	var r int64
	if g.D7 != nil {
		r = *g.D7
	}
	a := start(day)
	if g.D1 != nil && g.D7 != nil && len(a) >= 5 && *g.D1 >= 3**g.D7 {
		mid := len(a) / 2
		early, middle := median(a[:3]), median(a[mid-1:mid+2])
		if early < middle && middle < end {
			r = max(r, *g.D1)
		}
	}
	if r > 0 {
		days := max(0, float64(last.Available-floor)/float64(r))
		g.DaysLeft = &days
	}
	return g
}
func history(n *node.Node) []Sample {
	b, _ := os.ReadFile(n.State("disk", "history.jsonl"))
	var out []Sample
	for line := range bytes.Lines(b) {
		var s Sample
		if json.Unmarshal(line, &s) == nil {
			out = append(out, s)
		}
	}
	return out
}
func record(n *node.Node, now time.Time, ds []DiskInfo, marker string) error {
	if e := os.MkdirAll(n.State("disk"), 0700); e != nil {
		return e
	}
	f, e := os.OpenFile(n.State("disk", "history.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return e
	}
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); e != nil {
		f.Close()
		return e
	}
	defer node.Unlock(f)
	samples := history(n)
	for _, d := range ds {
		samples = append(samples, Sample{now, d.Total, d.Free, d.Used, marker, d.Mount})
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	last := map[string]time.Time{}
	for _, s := range samples {
		age := now.Sub(s.At)
		if age > 35*day || s.At.After(now.Add(time.Hour)) {
			continue
		}
		if s.Marker == "" {
			if last[s.Mount].Truncate(time.Hour) == s.At.Truncate(time.Hour) {
				continue
			}
			last[s.Mount] = s.At
		}
		if e := enc.Encode(s); e != nil {
			return e
		}
	}
	return node.WriteFile(n.State("disk", "history.jsonl"), buf.Bytes())
}
func trendsFrom(all []Sample, m settings.Machine, d DiskInfo, kind string, now time.Time) (Growth, []int64) {
	var s []Sample
	var points []int64
	var date string
	for _, v := range all {
		if v.Mount != d.Mount || v.Marker != "" {
			continue
		}
		s = append(s, v)
		if current := v.At.Format(time.DateOnly); date != current {
			date = current
			points = append(points, v.Available)
		} else {
			points[len(points)-1] = v.Available
		}
	}
	return ComputeGrowth(s, now, Policy(m, d.Total, d.Free, kind).Floor), points
}
func trends(n *node.Node, d DiskInfo, kind string, now time.Time) (Growth, []int64) {
	return trendsFrom(history(n), n.Me(), d, kind, now)
}
