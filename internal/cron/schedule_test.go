package cron

import (
	"strings"
	"testing"
	"time"
)

func TestNext(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ when, start, a, b string }{
		{"30 2 * * *", "2026-03-07", "03-07 02:30 EST", "03-08 03:00 EDT"},
		{"30 2 * * *", "2026-03-09", "03-09 02:30 EDT", "03-10 02:30 EDT"},
		{"30 1 * * *", "2026-11-01", "11-01 01:30 EDT", "11-02 01:30 EST"},
		{"5,20-35/5 9 * Jan,Mar mon-fri", "2026-01-03", "01-05 09:05 EST", "01-05 09:20 EST"},
		{"0 0 2 * 7", "2026-01-01", "01-02 00:00 EST", "01-04 00:00 EST"},
	} {
		start, _ := time.Parse("2006-01-02", test.start)
		runs, err := Next(test.when, "America/New_York", start, 2)
		if err != nil || runs[0].Format("01-02 15:04 MST") != test.a || runs[1].Format("01-02 15:04 MST") != test.b {
			t.Errorf("%s: %v %v", test.when, runs, err)
		}
	}
	for start, want := range map[string]string{ // jobs for every hour: nothing twice at the gap, both hours when repeated
		"2026-03-08T06:30:00Z": "01:45 EST, 03:15 EDT, 03:45 EDT", "2026-11-01T05:20:00Z": "01:45 EDT, 01:15 EST, 01:45 EST",
	} {
		at, _ := time.Parse(time.RFC3339, start)
		runs, err := Next("15,45 * * * *", "America/New_York", at, 3)
		var got []string
		for _, r := range runs {
			got = append(got, r.Format("15:04 MST"))
		}
		if err != nil || strings.Join(got, ", ") != want {
			t.Errorf("%s: %v %v", start, got, err)
		}
	}
	for _, bad := range []string{"* * * *", "*/0 * * * *", "60 * * * *", "0 0 31 FEB *", "* * * * 8", "* * * * fri-mon"} {
		if _, err := Next(bad, "UTC", time.Now(), 1); err == nil {
			t.Error(bad)
		}
	}
	if got, _ := Describe("5 9 * * Mon-Fri"); got != "at 09:05 on weekdays" {
		t.Error(got)
	}
	if got, _ := Describe("0 9 * * *"); got != "every day at 09:00" {
		t.Error(got)
	}
}
