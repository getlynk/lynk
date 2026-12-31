package disk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func put(t *testing.T, p string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(p), 0700))
	must(t, os.WriteFile(p, []byte("test"), 0600))
}
func TestWorktreeSafety(t *testing.T) {
	n := &node.Node{Home: node.Real(t.TempDir())}
	t.Setenv("HOME", n.Home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	main := filepath.Join(n.Home, "repo")
	root := filepath.Join(n.Home, "tree")
	must(t, os.Mkdir(main, 0700))
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("%v: %s", args, out)
		}
	}
	run(main, "init", "-b", "main")
	must(t, os.WriteFile(filepath.Join(main, ".gitignore"), []byte("node_modules/\ndata/\nbuild/\n"), 0600))
	for i := range 10 {
		put(t, filepath.Join(main, fmt.Sprint(i)))
	}
	put(t, filepath.Join(main, "app/readme"))
	run(main, "add", ".")
	run(main, "commit", "-m", "initial")
	run(main, "worktree", "add", "-b", "topic", root)
	check := func(want string, open bool) {
		t.Helper()
		_, got := removableWorktree(t.Context(), n, root, open)
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	put(t, filepath.Join(root, "node_modules/lib/file"))
	check("worktrees", false)
	put(t, filepath.Join(root, "data/lab/unique"))
	check("", false)
	must(t, os.RemoveAll(filepath.Join(root, "data")))
	a := activity{binds: []string{filepath.Join(root, "config")}}
	if !a.busy(n.Home, root) || a.busy(n.Home, root+"-v2") {
		t.Fatal("bind mount boundary")
	}
	for _, flag := range []string{"skip-worktree", "assume-unchanged"} {
		run(root, "update-index", "--"+flag, "0")
		check("", false)
		run(root, "update-index", "--no-"+flag, "0")
	}
	must(t, os.WriteFile(filepath.Join(main, ".git/info/exclude"), []byte(".env\n.env.local\n"), 0600))
	put(t, filepath.Join(root, ".env"))
	put(t, filepath.Join(root, "app/.env.local"))
	check("", false)
	old := SavedEnv
	defer func() { SavedEnv = old }()
	SavedEnv = func(_ context.Context, _ *node.Node, dir, name string) bool {
		return dir == root && (name == ".env" || name == "app/.env.local")
	}
	check("worktrees", false)
	must(t, os.Remove(filepath.Join(root, ".env")))
	must(t, os.Remove(filepath.Join(root, "app/.env.local")))
	run(main, "worktree", "lock", root)
	check("", false)
	run(main, "worktree", "unlock", root)
	put(t, filepath.Join(root, "feature"))
	check("", false)
	run(root, "add", "feature")
	run(root, "commit", "-m", "change")
	check("", false)
	run(main, "merge", "--squash", "topic")
	run(main, "commit", "-m", "squashed")
	check("worktrees-merged", true)
	for i := range 10 {
		must(t, os.Remove(filepath.Join(root, fmt.Sprint(i))))
	}
	check("", false)
	must(t, os.Remove(filepath.Join(root, "app/readme")))
	must(t, os.Remove(filepath.Join(root, "feature")))
	check("worktrees-broken", false)
	build := filepath.Join(main, "build")
	put(t, filepath.Join(build, "cache"))
	if !ignored(t.Context(), main, build) {
		t.Fatal("clean ignored build was kept")
	}
	for _, file := range []string{"release.aab", "mapping.txt"} {
		p := filepath.Join(build, file)
		put(t, p)
		if ignored(t.Context(), main, build) {
			t.Fatal("release eligible")
		}
		must(t, os.Remove(p))
	}
	run(main, "add", "-f", "build/cache")
	if ignored(t.Context(), main, build) {
		t.Fatal("tracked build eligible")
	}
}
func TestAgeAndSwap(t *testing.T) {
	base := node.Real(t.TempDir())
	p := filepath.Join(base, "build")
	other := filepath.Join(base, "other")
	put(t, filepath.Join(p, "one"))
	put(t, filepath.Join(other, "keep"))
	old := time.Now().Add(-3 * day)
	must(t, os.Chtimes(p, old, old))
	if ModAndChangeOld(p, time.Now().Add(-day)) {
		t.Fatal("fresh ctime ignored")
	}
	st, e := os.Lstat(p)
	must(t, e)
	must(t, os.Rename(p, p+".old"))
	must(t, os.Symlink(other, p))
	if removePath(p, st) == nil {
		t.Fatal("removed swapped symlink")
	}
	_, e = os.Stat(filepath.Join(other, "keep"))
	must(t, e)
}
func TestUseAndTimeout(t *testing.T) {
	if pathMatches("run /code/app-v2", "/code/app") || !pathMatches("run --dir=/code/app/lib", "/code/app") {
		t.Fatal("path boundary")
	}
	for _, s := range []string{
		"WorkingDirectory=" + expandHome("%h/code/app", "/home/u"),
		"EnvironmentFile=-/home/u/code/app/.env",
		expandHome("$HOME/code/app/run", "/home/u"),
		"file:///home/u/code/app/x.mjs",
		"-I/home/u/code/app",
		"--allow=/x,/home/u/code/app",
	} {
		if !pathMatches(s, "/home/u/code/app") {
			t.Fatalf("expected match for %q", s)
		}
	}
	if pathMatches("/home/u/code/app-v2", "/home/u/code/app") {
		t.Fatal("false prefix match")
	}
	for _, tc := range []struct {
		haystack, target string
		want             bool
	}{
		{"--cache", "cache", false},
		{"apt-cache", "cache", false},
		{"/var/cache", "cache", false},
		{"my-code/app", "code/app", false},
		{"WorkingDirectory=code/app", "code/app", true},
		{"node code/app/index.js", "code/app", true},
	} {
		if got := pathMatches(tc.haystack, tc.target); got != tc.want {
			t.Fatalf("pathMatches(%q, %q) = %v, want %v", tc.haystack, tc.target, got, tc.want)
		}
	}
	if (activity{text: "Description=Rebuild cache\nExecStart=/usr/bin/tool --cache\napt-cache policy\n"}).busy("/home/u", "/home/u/cache") {
		t.Fatal("prose falsely marked cache busy")
	}
	for _, text := range []string{"~/cache", "./cache", "/home/u/cache"} {
		if !(activity{text: text}).busy("/home/u", "/home/u/cache") {
			t.Fatalf("expected %q to mark cache busy", text)
		}
	}
	gotUnit := unitText("/usr/lib/systemd/system", "# comment cache\n[Unit]\nDescription=Update cache\nDocumentation=https://example.com/cache\nWorkingDirectory=%h/code/app\n")
	if gotUnit != "WorkingDirectory=%h/code/app" {
		t.Fatalf("unitText = %q", gotUnit)
	}
	n := &node.Node{Home: t.TempDir()}
	old, oldOutput, timeout := command, outputOn, dockerPruneTimeout
	defer func() { command = old; outputOn = oldOutput; dockerPruneTimeout = timeout }()
	command = func(context.Context, string, ...string) (string, error) { return "", errors.New("probe failed") }
	p, e := BuildPlan(t.Context(), n, Options{DryRun: true})
	must(t, e)
	if len(p.Warnings) == 0 || len(p.Items) != 0 {
		t.Fatalf("probe failure: %+v", p)
	}
	dockerPruneTimeout = time.Millisecond
	calls := 0
	outputOn = func(ctx context.Context, n *node.Node, host string, args ...string) (string, error) {
		calls++
		<-ctx.Done()
		return "", ctx.Err()
	}
	if _, e = dockerCall(t.Context(), n, dockerPruneTimeout, "tcp://remote", "info"); e == nil || calls != 0 {
		t.Fatal("contacted a remote engine")
	}
	p = Plan{Items: []Item{{Target: "docker-builds", Tier: "safe", remove: func(ctx context.Context) error {
		_, e := dockerCall(ctx, n, dockerPruneTimeout, "unix:///fake", "builder", "prune")
		return e
	}}, {Target: "uv", Tier: "safe", remove: func(context.Context) error { calls++; return nil }}}}
	r, e := RunPlan(t.Context(), n, p, Options{})
	must(t, e)
	if calls != 2 || r.Done != 1 || len(r.Warnings) == 0 {
		t.Fatal(r)
	}
}
func TestLockAndStop(t *testing.T) {
	n := &node.Node{Home: t.TempDir()}
	f, e := lock(n)
	must(t, e)
	_, e = BuildPlan(t.Context(), n, Options{})
	node.Unlock(f)
	var p *node.Problem
	if !errors.As(e, &p) || p.Code != "disk_busy" {
		t.Fatal(e)
	}
	old, wait := space, postCleanWait
	defer func() { space = old; postCleanWait = wait }()
	space = func(string) (int64, int64) { return 100 * gb, 50 * gb }
	postCleanWait = 0
	b := planner{n: n, o: Options{DryRun: true}}
	do := func(context.Context) error { return nil }
	b.offer(Item{Target: "trash", Tier: "ask"}, do)
	if len(b.p.Items) != 1 || b.p.Items[0].remove != nil {
		t.Fatal("ask item can be removed")
	}
	for _, target := range []string{"one", "two", "three"} {
		b.offer(Item{Target: target, Tier: "safe", AtLeast: gb}, do)
	}
	r, e := RunPlan(t.Context(), n, b.p, Options{})
	must(t, e)
	if r.Done != 2 || len(r.Warnings) != 1 {
		t.Fatal(r)
	}
	data, e := os.ReadFile(n.State("disk", "deletions.jsonl"))
	must(t, e)
	if strings.Count(string(data), "\n") != 4 {
		t.Fatal("missing audit rows")
	}
}
func TestDue(t *testing.T) {
	now := time.Date(2026, 1, 7, 9, 0, 0, 0, time.UTC)
	missed := three(now).AddDate(0, 0, -5)
	for _, tc := range []struct {
		name          string
		st            State
		mains         bool
		pct           int
		level         string
		night, urgent bool
	}{
		{"asleep", State{Next: missed, WakeAt: now.Add(-time.Minute)}, true, 80, "fine", false, false},
		{"catch up", State{Next: missed, WakeAt: now.Add(-15 * time.Minute)}, true, 80, "fine", true, false},
		{"already tried", State{Next: missed, Tried: now}, true, 80, "fine", false, false},
		{"clock back", State{Next: now.Add(day)}, true, 80, "fine", false, false},
		{"battery", State{Next: missed}, false, 80, "fine", false, false},
		{"low battery", State{}, false, 30, "tight", false, false},
		{"pressure", State{}, false, 31, "tight", false, true},
		{"freeze", State{Freeze: []string{"23:00-10:00 UTC"}}, true, 80, "emergency", false, false},
		{"pressure backoff", State{Next: missed, Backoff: now.Add(time.Hour)}, true, 100, "tight", true, false},
		{"fresh install", State{}, true, 100, "fine", false, false},
		{"far future next", State{Next: now.Add(30 * day)}, true, 100, "fine", false, false},
		{"busy", State{Busy: true}, true, 80, "fine", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			night, urgent, _ := Due(tc.st, now, tc.mains, tc.pct, tc.level)
			if night != tc.night || urgent != tc.urgent {
				t.Fatal(night, urgent)
			}
		})
	}
	wantNext := time.Date(2026, 1, 8, 3, 0, 0, 0, time.UTC)
	if got := nextThree(now); !got.Equal(wantNext) {
		t.Fatalf("nextThree(%v) = %v, want %v", now, got, wantNext)
	}
	if night, _, _ := Due(State{Next: wantNext}, wantNext.Add(time.Minute), true, 100, "fine"); !night {
		t.Fatal("expected nightly run after scheduled 03:00")
	}
	for _, tc := range []struct {
		name string
		st   State
		at   time.Time
		want bool
	}{
		{"fine recent", State{Looked: now.Add(-time.Hour), Next: wantNext}, now, false},
		{"fine 6h", State{Looked: now.Add(-slowInterval), Next: wantNext}, now, true},
		{"fast 1h", State{Looked: now.Add(-time.Hour), Next: wantNext, Fast: true}, now, true},
		{"nightly due", State{Looked: now.Add(-time.Hour), Next: now}, now, true},
		{"frozen at 03:00", State{Looked: now.Add(-time.Hour), Next: now, Freeze: []string{"08:00-10:00 UTC"}}, now, false},
		{"wake catch up", State{Looked: now.Add(-time.Hour), Next: missed, WakeAt: now.Add(-15 * time.Minute)}, now, true},
		{"clock back", State{Looked: now.Add(time.Hour), Next: wantNext}, now, true},
	} {
		t.Run("look/"+tc.name, func(t *testing.T) {
			if got := lookDue(tc.st, tc.at); got != tc.want {
				t.Fatalf("lookDue = %v, want %v", got, tc.want)
			}
		})
	}
	d6, d10, d20 := 6.0, 10.0, 20.0
	for _, tc := range []struct {
		name string
		ds   []DiskInfo
		want bool
	}{
		{"all fine", []DiskInfo{{Mount: "/", Level: "fine"}, {Mount: "/data", Level: "fine", Growth: &Growth{DaysLeft: &d20}}}, false},
		{"tmp watch", []DiskInfo{{Mount: "/", Level: "fine"}, {Mount: "/tmp", Level: "watch"}}, true},
		{"home regrowth", []DiskInfo{{Mount: "/", Level: "fine", Growth: &Growth{DaysLeft: &d6}}}, true},
		{"data regrowth", []DiskInfo{{Mount: "/", Level: "fine"}, {Mount: "/data", Level: "fine", Growth: &Growth{DaysLeft: &d10}}}, true},
		{"data slow", []DiskInfo{{Mount: "/", Level: "fine"}, {Mount: "/data", Level: "fine", Growth: &Growth{DaysLeft: &d20}}}, false},
	} {
		t.Run("fast/"+tc.name, func(t *testing.T) {
			if got := needsFast(tc.ds); got != tc.want {
				t.Fatalf("needsFast = %v, want %v", got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		st     State
		told   Told
		freeze []string
		want   bool
	}{
		{"fine fresh", State{Looked: now.Add(-7 * time.Hour)}, Told{Looked: now.Add(-7 * time.Hour)}, nil, false},
		{"fine overdue", State{Looked: now.Add(-9 * time.Hour)}, Told{Looked: now.Add(-9 * time.Hour)}, nil, true},
		{"fast fresh", State{Looked: now.Add(-90 * time.Minute), Fast: true}, Told{Looked: now.Add(-90 * time.Minute), Disks: []DiskInfo{{Mount: "/tmp", Level: "watch"}}}, nil, false},
		{"fast overdue", State{Looked: now.Add(-3 * time.Hour), Fast: true}, Told{Looked: now.Add(-3 * time.Hour), Disks: []DiskInfo{{Mount: "/tmp", Level: "watch"}}}, nil, true},
		{"old peer overdue", State{Next: now.Add(-3 * time.Hour)}, Told{Next: now.Add(-3 * time.Hour)}, nil, true},
		{"old peer frozen", State{Next: now.Add(-3 * time.Hour), Freeze: []string{"08:00-10:00 UTC"}}, Told{Next: now.Add(-3 * time.Hour)}, []string{"08:00-10:00 UTC"}, false},
	} {
		t.Run("overdue/"+tc.name, func(t *testing.T) {
			if got := overdue(tc.st, now) != ""; got != tc.want {
				t.Fatalf("overdue = %v, want %v", got, tc.want)
			}
			if got := overdueTold(tc.told, tc.freeze, now) != ""; got != tc.want {
				t.Fatalf("overdueTold = %v, want %v", got, tc.want)
			}
		})
	}
}
func TestGrowth(t *testing.T) {
	now := time.Now()
	for _, step := range []int{1, 6} {
		t.Run(fmt.Sprintf("%dh", step), func(t *testing.T) {
			var s []Sample
			for h := 168; h >= 0; h -= step {
				used := int64(0)
				if h < 12 {
					used = 24 * gb
				}
				s = append(s, Sample{At: now.Add(-time.Duration(h) * time.Hour), Total: 200 * gb, Available: 100 * gb, Used: used})
			}
			g := ComputeGrowth(s, now, 0)
			if g.DaysLeft == nil || *g.DaysLeft < 25 {
				t.Fatal("one short spike set the rate", g)
			}
			for i := range s {
				h := (len(s) - 1 - i) * step
				if h <= 24 {
					s[i].Used = int64(24-h) * gb
				}
			}
			g = ComputeGrowth(s, now, 0)
			if g.DaysLeft == nil || *g.DaysLeft > 5 {
				t.Fatal("sustained growth missed", g)
			}
			s[len(s)-1].Total *= 2
			g = ComputeGrowth(s, now, 0)
			if !g.Resized || g.DaysLeft != nil {
				t.Fatal(g)
			}
		})
	}
}
func TestHardlinksAndHistory(t *testing.T) {
	root := node.Real(t.TempDir())
	a, b := filepath.Join(root, "one"), filepath.Join(root, "two")
	put(t, a)
	must(t, os.Link(a, b))
	x, e := os.Stat(a)
	must(t, e)
	y, e := os.Stat(b)
	must(t, e)
	var c Category
	seen := counter{}
	seen.add(&c, x)
	seen.add(&c, y)
	if c.Bytes != blocks(x) || c.AtLeast != 0 {
		t.Fatal(c)
	}
	n := &node.Node{Home: root}
	now := time.Now().Truncate(time.Hour)
	for _, offset := range []time.Duration{-3 * day, -3*day + time.Minute, -day, -day + time.Minute, -day + 15*time.Minute} {
		must(t, record(n, now.Add(offset), []DiskInfo{{Mount: "/", Total: 100 * gb, Free: 80 * gb, Used: 20 * gb}}, ""))
	}
	must(t, record(n, now, []DiskInfo{{Mount: "/", Total: 100 * gb, Free: 80 * gb, Used: 20 * gb}}, "before"))
	if h := history(n); len(h) != 3 || h[len(h)-1].Marker != "before" {
		t.Fatal(h)
	}
	if _, pts := trends(n, DiskInfo{Mount: "/", Total: 100 * gb, Free: 80 * gb}, "home", now); len(pts) == 0 || pts[len(pts)-1] != 80*gb {
		t.Fatalf("expected available bytes in daily chart, got %v", pts)
	}
	for h := 168; h >= 0; h -= 6 {
		used := int64(1500*gb) + int64(168-h)*gb/2
		avail := 1900*gb - used
		must(t, record(n, now.Add(-time.Duration(h)*time.Hour), []DiskInfo{{Mount: "/data", Total: 1900 * gb, Free: avail, Used: used}}, ""))
	}
	ds := []DiskInfo{{Mount: "/", Total: 100 * gb, Free: 80 * gb}, {Mount: "/data", Total: 1900 * gb, Free: 316 * gb}}
	sum := summarize(n, State{}, now, ds)
	if sum.Disks[1].Growth == nil || sum.Disks[1].Growth.DaysLeft == nil {
		t.Fatalf("expected per-disk growth for /data, got %+v", sum.Disks[1])
	}
	snap := ScanSnapshot{At: now, Breakdown: []Category{{Name: "go", Bytes: gb}, {Name: "cannot-look-inside", Bytes: 2 * gb}}}
	if got := TopGrowers(ScanSnapshot{}, snap); len(got) != 1 || got[0].Name != "go" {
		t.Fatal(got)
	}
}
func TestSummaryAndPolicy(t *testing.T) {
	var v Told
	for i := range 100 {
		v.Breakdown = append(v.Breakdown, Category{Name: "files", Bytes: 123456789})
		v.Daily = append(v.Daily, int64(i)*gb)
		v.Growers = append(v.Growers, Grower{"files", gb})
	}
	r := RoundTold(v)
	data, e := json.Marshal(r)
	must(t, e)
	if len(data) >= 4096 || len(r.Daily) != 28 || len(r.Growers) != 5 || len(r.Breakdown) != 12 || r.Breakdown[0].Bytes != 1e8 {
		t.Fatal("bad summary")
	}
	if !ValidKeep("images") || !ValidKeep("~/code/app") || ValidKeep("../bad") || ValidKeep("unknown") || !KeptPath("/home", "/home/code", []string{"~/code/app"}) || KeptPath("/home", "/home/code/app-v2", []string{"code/app"}) {
		t.Fatal("keep boundary")
	}
	if Policy(settings.Machine{Person: "user"}, 500*gb, gb, "home").Moderate || Policy(settings.Machine{}, 100*gb, 15*gb, "tmpfs").Level != "tight" {
		t.Fatal("wrong pressure policy")
	}
	if p := Policy(settings.Machine{Disk: &settings.Disk{WarnGB: 200}}, 1000*gb, 150*gb, "home"); p.Tight != 200*gb || p.Level != "tight" {
		t.Fatalf("warn_gb did not set tight threshold: %+v", p)
	}
	if p := Policy(settings.Machine{Disk: &settings.Disk{FloorGB: 900}}, 500*gb, 100*gb, "home"); p.Floor != 250*gb {
		t.Fatalf("floor_gb not capped at 50%%: %+v", p)
	}
	pool := Policy(settings.Machine{Disk: &settings.Disk{WarnGB: 400, FloorGB: 300}}, 1900*gb, 307*gb, "data")
	if pool.Watch != 150*gb || pool.Tight != 100*gb || pool.Floor != 50*gb || pool.Level != "fine" {
		t.Fatalf("wrong storage pool policy: %+v", pool)
	}
	if p := Policy(settings.Machine{}, 1900*gb, 90*gb, "data"); p.Level != "tight" {
		t.Fatalf("expected tight pool at 90 GB, got %+v", p)
	}
	if p := Policy(settings.Machine{}, 1900*gb, 40*gb, "data"); p.Level != "emergency" || p.Moderate {
		t.Fatalf("expected non-moderate emergency pool at 40 GB, got %+v", p)
	}
	if p := Policy(settings.Machine{}, 200*gb, 150*gb, "data"); p.Watch != 30*gb || p.Tight != 20*gb || p.Floor != 10*gb {
		t.Fatalf("expected percentage limits on small data disk, got %+v", p)
	}
	rate, days := int64(123456789), 12.34
	roundedTold := RoundTold(Told{Disks: []DiskInfo{{Mount: "/", Total: 100 * gb, Free: 50 * gb}, {Mount: "/data", Total: 1900 * gb, Free: 300 * gb, Growth: &Growth{D7: &rate, DaysLeft: &days}}}})
	if roundedTold.Disks[1].Growth == nil || *roundedTold.Disks[1].Growth.D7 != 1e8 || *roundedTold.Disks[1].Growth.DaysLeft != 12.3 {
		t.Fatalf("per-disk growth not rounded: %+v", roundedTold.Disks[1].Growth)
	}
	for _, p := range []string{
		"/Users/u/Desktop", "/Users/u/Documents", "/Users/u/Downloads",
		"/Users/u/Movies", "/Users/u/Music", "/Users/u/Pictures", "/Users/u/.Trash",
		"/Users/u/Library/Containers", "/Users/u/Library/Group Containers",
		"/Users/u/Library/Application Support", "/Users/u/Library/Mobile Documents",
		"/Users/u/Library/CloudStorage", "/Users/u/Library/Mail",
		"/Users/u/Library/Messages", "/Users/u/Library/Safari",
		"/Users/u/Library/Caches/com.apple.Safari",
		"/Volumes/USB", "/Network/Share",
		"/private/var/folders", "/private/var/folders/ab/cd/C/app", "/private/var/folders/ab/cd/T/com.apple.app",
	} {
		if !darwinProtected("/Users/u", p) {
			t.Fatalf("expected %q to be protected on darwin", p)
		}
	}
	for _, p := range []string{
		"/Users/u/code/app",
		"/Users/u/Library/Developer/Xcode/DerivedData",
		"/Users/u/Library/Caches/go-build",
		"/Users/u/Library/Android/sdk",
		"/System/Volumes/Data/Users/u/Library/Developer/CoreSimulator",
		"/private/var/folders/ab/cd/T/go-build123",
	} {
		if darwinProtected("/Users/u", p) {
			t.Fatalf("expected %q to be allowed on darwin", p)
		}
	}
}

func TestCleanExceptions(t *testing.T) {
	n := testnet.New(t, "one").Node["one"]
	t.Setenv("LYNK_HOME", n.Home)
	var out bytes.Buffer
	code := cli.Commands(Commands()).Main(t.Context(), []string{"disk", "set", "one", "--keep", "iamges"}, strings.NewReader(""), &out, &out)
	if code == 0 || !strings.Contains(out.String(), "unknown keep item") {
		t.Fatal("expected invalid keep item", out.String())
	}

	home := node.Real(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	cache := filepath.Join(home, "cache")
	must(t, os.Mkdir(cache, 0700))
	must(t, os.WriteFile(filepath.Join(home, "uv"), []byte("#!/bin/sh\nexit 1\n"), 0700))
	old, oldOutput := command, outputOn
	defer func() { command, outputOn = old, oldOutput }()
	command = func(context.Context, string, ...string) (string, error) { return cache, nil }
	outputOn = func(context.Context, *node.Node, string, ...string) (string, error) { return "", nil }
	for _, k := range []string{"docker", "images", "uv", "./code"} {
		b := planner{ctx: t.Context(), n: &node.Node{Home: home}, m: settings.Machine{Keep: []string{k}}, ms: []mount{{path: "/", kind: "ext4"}}, a: activity{engines: []docker.Engine{{Host: "unix:///fake"}}}}
		b.docker()
		b.tool("uv", "safe", "uv", "uv", "cache", "prune")
		for target, want := range map[string]bool{"docker-builds": k != "docker", "docker-dangling": k != "docker" && k != "images", "uv": k != "uv"} {
			if slices.ContainsFunc(b.p.Items, func(i Item) bool { return i.Target == target }) != want {
				t.Fatalf("keep %s, wrong plan for %s", k, target)
			}
		}
	}
}

func TestImageScope(t *testing.T) {
	old := outputOn
	defer func() { outputOn = old }()
	var removed []string
	outputOn = func(_ context.Context, _ *node.Node, _ string, args ...string) (string, error) {
		switch args[1] {
		case "ls":
			return "other owned converter dangling", nil
		case "inspect":
			tag := "example:tag"
			if args[2] == "converter" {
				tag = "ghcr.io/getlynk/lynk-convert:" + node.Version
			}
			var tags []string
			if args[2] != "dangling" {
				tags = []string{tag}
			}
			labels := map[string]string{}
			if args[2] == "owned" {
				labels["com.docker.compose.project"] = "lynk-demo"
			}
			raw, e := json.Marshal([]any{map[string]any{"Created": time.Now().Add(-30 * day), "RepoTags": tags, "Config": map[string]any{"Labels": labels}}})
			return string(raw), e
		case "rm":
			removed = append(removed, args[len(args)-1])
		}
		return "", nil
	}
	b := planner{ctx: t.Context(), n: &node.Node{Home: t.TempDir()}, m: settings.Machine{AllImages: true, Docker: "unix:///fake"}, now: time.Now(), o: Options{Tier: "moderate"}, a: activity{engines: []docker.Engine{{Host: "unix:///fake"}}}}
	b.docker()
	for target, want := range map[string][]string{"docker-dangling": {"owned", "dangling"}, "docker-images": {"other", "owned", "dangling"}} {
		removed = nil
		for _, i := range b.p.Items {
			if i.Target == target {
				must(t, i.remove(t.Context()))
			}
		}
		if !slices.Equal(removed, want) {
			t.Fatal(target, removed)
		}
	}
}

// Move the planning clock forward because changing mtime also refreshes ctime.
func stoppedBuilds(t *testing.T, alias bool) {
	home := node.Real(t.TempDir())
	n := &node.Node{Home: home}
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	tmp := filepath.Join(home, "tmp")
	must(t, os.Mkdir(tmp, 0700))
	if alias {
		link := filepath.Join(home, "alias")
		must(t, os.Symlink(tmp, link))
		t.Setenv("TMPDIR", link)
	} else {
		t.Setenv("TMPDIR", tmp)
	}
	now := time.Now().Add(25 * time.Hour)
	cache := filepath.Join(home, "cache")
	old := filepath.Join(cache, "0a", strings.Repeat("a", 64)+"-d")
	recent := filepath.Join(cache, "0a", strings.Repeat("b", 64)+"-d")
	note := filepath.Join(cache, "trim.txt")
	for _, p := range []string{old, recent, note} {
		put(t, p)
	}
	must(t, os.Chtimes(recent, now, now))
	want := map[string]bool{"go-build-old": true, "lynk-test-old": true, "lynk-test-new": false, "keep": false}
	for name := range want {
		p := filepath.Join(tmp, name)
		must(t, os.Mkdir(p, 0700))
		if name == "lynk-test-new" {
			must(t, os.Chtimes(p, now, now))
		}
	}
	clock, cmd, stat, wait := planNow, command, space, postCleanWait
	defer func() { planNow, command, space, postCleanWait = clock, cmd, stat, wait }()
	planNow = func() time.Time { return now }
	command = func(_ context.Context, name string, _ ...string) (string, error) {
		if name == "go" {
			return cache, nil
		}
		return "1 idle", nil
	}
	space = func(p string) (int64, int64) {
		if p == cache {
			return 1024, 512
		}
		return 100 * gb, 50 * gb
	}
	postCleanWait = 0
	o := Options{DryRun: alias, Only: []string{"tmp-tests", "go"}}
	plan, e := BuildPlan(t.Context(), n, o)
	must(t, e)
	for name, planned := range want {
		if slices.ContainsFunc(plan.Items, func(i Item) bool { return i.Path == filepath.Join(tmp, name) }) != planned {
			t.Fatal(name, plan)
		}
	}
	r, e := RunPlan(t.Context(), n, plan, o)
	must(t, e)
	check := func(p string, remove bool) {
		_, e := os.Stat(p)
		if remove && !alias {
			if !os.IsNotExist(e) {
				t.Errorf("%s was not removed: %v (items=%+v warnings=%v)", p, e, plan.Items, r.Warnings)
			}
		} else {
			must(t, e)
		}
	}
	for name, planned := range want {
		check(filepath.Join(tmp, name), planned)
	}
	check(old, true)
	check(recent, false)
	check(note, false)
}

func TestCleanStoppedBuilds(t *testing.T) { stoppedBuilds(t, false) }

func TestBlockedScanDoesNotStopJob(t *testing.T) {
	n := testnet.New(t, "one").Node["one"]
	repo := settings.Repo{Dir: n.Data("settings")}
	files, e := repo.Load(t.Context())
	must(t, e)
	m := n.Me()
	m.Disk = &settings.Disk{Auto: "off"}
	files, e = repo.Save(t.Context(), settings.Change{
		Base:  files.Rev,
		By:    "test",
		Why:   "disable auto cleanup",
		Files: map[string]string{"machines/one.yaml": settings.Encode(m)},
	})
	must(t, e)
	must(t, node.WriteJSON(n.Data("settings.json"), files))
	n, e = node.OpenAt(n.Home)
	must(t, e)
	t.Setenv("HOME", n.Home)
	t.Setenv("PATH", n.Home)
	must(t, os.WriteFile(filepath.Join(n.Home, "pmset"), []byte("#!/bin/sh\necho \"Now drawing from 'AC Power' 100%\"\n"), 0700)) // on a Mac: plugged in
	d := node.NewDaemon(n)
	blocked := filepath.Join(n.Home, "blocked")
	must(t, os.Mkdir(blocked, 0700))
	blockedInfo, e := os.Stat(blocked)
	must(t, e)
	prevLast := time.Now().Add(-24 * time.Hour).Round(0)
	prevTried := time.Now().Add(-24 * time.Hour).Round(0)
	must(t, node.WriteJSON(n.State("disk", "state.json"), State{
		Next:  time.Now().Add(-time.Hour).Round(0),
		Tried: prevTried,
		Last:  prevLast,
	}))
	oldReadDir, oldTimeout, oldBusy := readDir, scanTimeout, diskBusy
	diskBusy = func() bool { return false } // a backup on this machine must not decide
	release := make(chan struct{})
	entered := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	var opens atomic.Int32
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(release) })
		deadline := time.Now().Add(2 * time.Second)
		for scanBusy.Load() && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		readDir, scanTimeout, diskBusy = oldReadDir, oldTimeout, oldBusy
	})
	scanTimeout = 50 * time.Millisecond
	readDir = func(p string) ([]os.DirEntry, error) {
		if filepath.Base(p) == "blocked" {
			opens.Add(1)
			enterOnce.Do(func() { close(entered) })
			<-release
			return nil, nil
		}
		return []os.DirEntry{fs.FileInfoToDirEntry(blockedInfo)}, nil
	}
	w := &watcher{}
	must(t, w.check(t.Context(), d))
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("scan never entered blocked dir")
	}
	st := load[State](n, "state.json")
	if !st.Tried.After(prevTried) || !st.Last.Equal(prevLast) || st.Warning != "Scan timed out" {
		t.Fatalf("unexpected state after blocked scan: %+v", st)
	}
	second := Scan(t.Context(), n)
	if len(second) == 0 || !second[0].Partial || !slices.Contains(second[0].Notes, "Previous scan is still blocked") {
		t.Fatalf("expected second scan to skip while blocked, got %+v", second)
	}
	w.st.Fast = true
	must(t, w.check(t.Context(), d))
	if got := opens.Load(); got != 1 {
		t.Fatalf("blocked dir opened %d times, want 1", got)
	}
	releaseOnce.Do(func() { close(release) })
	deadline := time.Now().Add(2 * time.Second)
	for scanBusy.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if scanBusy.Load() {
		t.Fatal("scanBusy stayed set after blocked read returned")
	}
}

func TestRestartGuard(t *testing.T) {
	home := node.Real(t.TempDir())
	script := filepath.Join(home, "guard.sh")
	must(t, os.WriteFile(script, []byte("#!/bin/sh\ndf -h /\ndocker start demo\n"), 0700))
	old := command
	defer func() { command = old }()
	n := &node.Node{Home: home}
	for _, tc := range []struct {
		name, cron string
		want       bool
	}{
		{"commented", "# */5 * * * * " + script + "\n", false},
		{"active", "*/5 * * * * " + script + "\n", true},
		{"benign", "*/5 * * * * df -h / # restart-note\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command = func(_ context.Context, name string, _ ...string) (string, error) {
				if name == "crontab" {
					return tc.cron, nil
				}
				return "", nil
			}
			if got := restartGuard(t.Context(), n); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
