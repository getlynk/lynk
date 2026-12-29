package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

var aliases = map[string]string{
	"@hourly": "0 * * * *", "@daily": "0 0 * * *", "@midnight": "0 0 * * *",
	"@weekly": "0 0 * * 0", "@monthly": "0 0 1 * *", "@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *",
}

type field struct {
	min, max int
	names    []string
	bits     uint64
	star     bool
}

func (f field) has(n int) bool { return f.bits&(1<<n) != 0 }

func (f field) value(s string) (int, error) {
	for i, name := range f.names {
		if s == name || s == name[:3] {
			return i + f.min, nil
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < f.min || n > f.max || strings.HasPrefix(s, "+") {
		return 0, fmt.Errorf("use a value from %d to %d", f.min, f.max)
	}
	return n, nil
}

func (f *field) parse(s string) error {
	for part := range strings.SplitSeq(s, ",") {
		span, str, stepped := strings.Cut(part, "/")
		step := 1
		if stepped {
			var err error
			step, err = strconv.Atoi(str)
			if err != nil || step < 1 || step > f.max+1 {
				return fmt.Errorf("use a positive step up to %d", f.max+1)
			}
		}
		lo, hi := f.min, f.max
		if span == "*" {
			f.star = true
		} else {
			a, b, pair := strings.Cut(span, "-")
			var err error
			if lo, err = f.value(a); err != nil {
				return err
			}
			if pair {
				if hi, err = f.value(b); err != nil {
					return err
				}
				if hi < lo {
					return fmt.Errorf("put the smaller value first")
				}
			} else if !stepped {
				hi = lo
			}
		}
		for i := lo; i <= hi; i += step {
			f.bits |= 1 << i
		}
	}
	return nil
}

type schedule struct{ minute, hour, day, month, week field }

func parse(when string) (schedule, error) {
	var s schedule
	when = strings.ToLower(strings.TrimSpace(when))
	if x, ok := aliases[when]; ok {
		when = x
	}
	parts := strings.Fields(when)
	if len(parts) != 5 {
		return s, fmt.Errorf("use five fields (minute hour day month weekday), or @hourly, @daily, @weekly, @monthly or @yearly")
	}
	s.minute.max = 59
	s.hour.max = 23
	s.day.min, s.day.max = 1, 31
	s.month.min, s.month.max = 1, 12
	s.month.names = strings.Fields("january february march april may june july august september october november december")
	s.week.max = 7
	s.week.names = strings.Fields("sunday monday tuesday wednesday thursday friday saturday")
	for i, f := range []*field{&s.minute, &s.hour, &s.day, &s.month, &s.week} {
		if err := f.parse(parts[i]); err != nil {
			return s, fmt.Errorf("schedule field %d: %w", i+1, err)
		}
	}
	if s.week.has(7) {
		s.week.bits |= 1
	}
	s.week.max = 6
	return s, nil
}

func (s schedule) onDay(t time.Time) bool {
	d, w := s.day.has(t.Day()), s.week.has(int(t.Weekday()))
	if s.day.star || s.week.star {
		return d && w && s.month.has(int(t.Month()))
	}
	return (d || w) && s.month.has(int(t.Month()))
}

// shift says when the clock was last changed before t, and by how much.
func shift(t time.Time) (time.Time, time.Duration) {
	at, _ := t.ZoneBounds()
	if at.IsZero() {
		return at, 0
	}
	_, now := t.Zone()
	_, before := at.Add(-time.Second).Zone()
	return at, time.Duration(now-before) * time.Second
}

// repeated: the clock was set back, and shows this time for the second time. A job for a fixed hour ran the first time.
func repeated(t time.Time) bool {
	at, by := shift(t)
	return by < 0 && t.Sub(at) < -by
}

// skipped: the clock was just set forward, over a time at which a job for a fixed hour was due. It runs now instead.
func (s schedule) skipped(t time.Time) bool {
	at, by := shift(t)
	if by <= 0 || !t.Equal(at) {
		return false
	}
	wall := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, time.UTC)
	for w := wall.Add(-by); w.Before(wall); w = w.Add(time.Minute) {
		if s.onDay(w) && s.hour.has(w.Hour()) && s.minute.has(w.Minute()) {
			return true
		}
	}
	return false
}

// next walks real instants. When the clock changes, jobs for every hour simply go on, and jobs for a fixed hour run exactly once.
// Never jump across a zone transition, even one that shifts only half an hour.
func (s schedule) next(after time.Time) time.Time {
	t := after.Truncate(time.Minute).Add(time.Minute)
	end := t.AddDate(9, 0, 0) // February 29 can be eight years away.
	for t.Before(end) {
		step := 60 - t.Minute()
		if s.onDay(t) && s.hour.has(t.Hour()) {
			if s.minute.has(t.Minute()) && (s.hour.star || !repeated(t)) {
				return t
			}
			step = 1
		}
		if !s.hour.star && s.skipped(t) {
			return t
		}
		next := t.Add(time.Duration(step) * time.Minute)
		if _, change := t.ZoneBounds(); change.After(t) && change.Before(next) {
			next = change
		}
		t = next
	}
	return time.Time{}
}

// Next returns count runs strictly after the given instant, in the chosen zone.
func Next(when, zone string, after time.Time, count int) ([]time.Time, error) {
	s, err := parse(when)
	if err != nil {
		return nil, err
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, fmt.Errorf("use a time zone such as Europe/London: %w", err)
	}
	var runs []time.Time
	for range count {
		after = s.next(after.In(loc))
		if after.IsZero() {
			return nil, fmt.Errorf("that schedule has no matching date")
		}
		runs = append(runs, after)
	}
	return runs, nil
}

func (f field) words() string {
	var items []string
	for i := f.min; i <= f.max; i++ {
		if !f.has(i) {
			continue
		}
		value := strconv.Itoa(i)
		if f.names != nil {
			name := f.names[i-f.min]
			value = strings.ToUpper(name[:1]) + name[1:]
		}
		items = append(items, value)
	}
	if len(items) == f.max-f.min+1 {
		return ""
	}
	return strings.Join(items, ", ")
}

// Describe says a schedule in plain English.
func Describe(when string) (string, error) {
	s, err := parse(when)
	if err != nil {
		return "", err
	}
	m, h, d, mo, w := s.minute.words(), s.hour.words(), s.day.words(), s.month.words(), s.week.words()
	text := "every minute"
	if m != "" {
		text = "at minute " + m + " of every hour"
		if m == "0" {
			text = "every hour"
		}
		for k := 2; k < 60; k++ {
			var bits uint64
			for i := 0; i < 60; i += k {
				bits |= 1 << i
			}
			if bits == s.minute.bits {
				text = fmt.Sprintf("every %d minutes", k)
				break
			}
		}
	}
	if h != "" {
		if !strings.Contains(m, ",") && m != "" && !strings.Contains(h, ",") {
			text = fmt.Sprintf("at %02s:%02s", h, m)
			if d == "" && w == "" {
				text = "every day " + text
			}
		} else {
			text = "every minute"
			if m != "" {
				text = "at minute " + m
			}
			text += " during hour " + h + " (24-hour clock)"
		}
	}
	if d != "" {
		text += " on day " + d + " of the month"
	}
	if w != "" {
		if d == "" {
			text += " on "
		} else if s.day.star || s.week.star {
			text += " and on "
		} else {
			text += " or on "
		}
		if w == "Monday, Tuesday, Wednesday, Thursday, Friday" {
			w = "weekdays"
		}
		text += w
	}
	if mo != "" {
		text += " in " + mo
	}
	return text, nil
}
