package runner

import (
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

// hubtest plays GitHub.
type hubtest struct {
	mu     sync.Mutex
	public bool
	say    map[string]func(news)
	names  []string
	gone   []string
}

func (g *hubtest) Listen(ctx context.Context, r settings.Runner, tell func(session, news) error) error {
	say := make(chan news)
	g.mu.Lock()
	g.say[r.Name] = func(n news) { say <- n }
	g.mu.Unlock()
	n := news{}
	for {
		if err := tell(g, n); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case n = <-say:
		}
	}
}
func (g *hubtest) Leave(_ context.Context, repo, label string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gone = append(g.gone, repo+" "+label)
	return nil
}
func (g *hubtest) Private(context.Context, string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.public, nil
}
func (g *hubtest) Register(_ context.Context, name string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.names = append(g.names, name)
	return "one-time-key", nil
}
func (g *hubtest) Unregister(_ context.Context, name string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.names = slices.DeleteFunc(g.names, func(n string) bool { return n == name })
	return nil
}
func (g *hubtest) tell(t *testing.T, w *testnet.Net, name string, n news) {
	t.Helper()
	var say func(news)
	w.Wait("a listener for "+name, func() bool { g.mu.Lock(); defer g.mu.Unlock(); say = g.say[name]; return say != nil })
	say(n)
}

// Once for all tests: a daemon that ends still reads them. Real jobs, see TestGitHub, keep the real ones.
func init() {
	if os.Getenv("LYNK_RUNNER_TRY") == "" {
		beat, settle, recheck = 30*time.Millisecond, 70*time.Millisecond, 80*time.Millisecond
	}
}

func fakeDocker(t *testing.T) {
	t.Helper()
	bin := t.TempDir() // never the real Docker: LYNK clears away there what the settings don't know. And as slow as it is
	if err := os.WriteFile(bin+"/docker", []byte("#!/bin/sh\nsleep 0.01\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("LYNK_PROGRAM", testnet.Program(t))
}

func network(t *testing.T, g *hubtest) (*testnet.Net, *node.Daemon, func(string) *node.Daemon) {
	g.say = map[string]func(news){}
	w := testnet.New(t, "one", "two", "three")
	free := map[string]int64{"one": 1 << 30, "two": 60 << 30, "three": 30 << 30}
	begin := func(name string) *node.Daemon {
		return w.Start(name, func(d *node.Daemon) {
			work := start(d, g)
			work.begin = func(_ context.Context, o order) error { // like a job on a Mac, with a program of our own
				if o.Dockerfile == "broken" && name == "two" {
					return os.ErrInvalid
				}
				dir := work.folder(o.ID)
				if err := os.MkdirAll(dir, 0700); err != nil {
					return err
				}
				return work.launch(o, dir, "sh", "-c", `echo "Running job"; while [ -d "$PWD" ] && [ ! -e end ]; do sleep 0.05; done`)
			}
			_ = d.Tell("machine", machine.Facts{OS: "linux", Arch: "amd64", Cores: 8, Memory: 64 << 30, MemFree: free[name], DiskFree: 100 << 30, Tools: map[string]machine.Tool{"docker": {OK: true}}})
		})
	}
	begin("two")
	begin("three")
	hub := begin("one")
	t.Cleanup(func() {
		for _, n := range w.Node {
			for _, p := range (&worker{d: &node.Daemon{Node: n}}).processes() {
				_ = os.WriteFile(n.Data("runner", "runs", p.ID, "end"), nil, 0600)
			}
		}
	})
	w.Wait("reports", func() bool {
		looks := hub.Looks()
		for name := range free {
			if l := looks[name]; l.Away || l.Parts["machine"] == nil {
				return false
			}
		}
		return len(looks) == 3
	})
	return w, hub, begin
}

func save(t *testing.T, d *node.Daemon, r settings.Runner, dockerfile string) {
	t.Helper()
	if _, err := d.Save(t.Context(), "test", "test", func(settings.Files) (map[string]string, error) {
		return map[string]string{"runners/" + r.Name + ".yaml": settings.Encode(r), "runners/" + r.Name + ".Dockerfile": dockerfile}, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func state(t *testing.T, d *node.Daemon, name string) (State, []Run) {
	states, runs, _, err := told(t.Context(), d.Node)
	if err != nil {
		t.Fatal(err)
	}
	return states[name], slices.DeleteFunc(runs, func(r Run) bool { return r.Runner != name || r.State != "running" })
}

func TestJobs(t *testing.T) {
	fakeDocker(t)
	t.Run("restart and cancellation", testRestartJobs)
	t.Run("broken machine is left alone", testBrokenMachineIsLeftAlone)
}

func testRestartJobs(t *testing.T) {
	t.Parallel()
	g := &hubtest{}
	w, hub, begin := network(t, g)
	save(t, hub, settings.Runner{Name: "app", Repo: "me/app", Label: "lynk", Most: 2, Memory: 8}, "")
	g.tell(t, w, "app", news{Jobs: 3})
	var s State
	var runs []Run
	w.Wait("two runners, and one job that waits", func() bool {
		s, runs = state(t, hub, "app")
		return len(runs) == 2 && s.Waiting == 1
	})
	if runs[0].Machine != "two" || !strings.Contains(s.Why, "limit") {
		t.Fatalf("not where the room is, or no reason: %+v %+v", runs, s)
	}

	// A job outlives the daemon next to it, and its end makes room for the next.
	job := Job{Run: runs[0].ID, Repo: "me/app", Name: "test", Link: "https://github.com/me/app/actions/runs/1", Start: time.Now()}
	g.tell(t, w, "app", news{Jobs: 3, Started: []Job{job}})
	w.Stop("two")
	two := begin("two")
	w.Wait("the same runners", func() bool { _, now := state(t, hub, "app"); return len(now) == 2 && now[0].ID == runs[0].ID })
	if err := os.WriteFile(two.Data("runner", "runs", job.Run, "end"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	job.End, job.Result = time.Now(), "succeeded"
	g.tell(t, w, "app", news{Jobs: 2, Finished: []Job{job}})
	w.Wait("the third job's runner", func() bool {
		s, runs = state(t, hub, "app")
		return len(runs) == 2 && s.Waiting == 0 && !slices.ContainsFunc(runs, func(r Run) bool { return r.ID == job.Run })
	})
	if len(s.Jobs) != 1 || s.Jobs[0].Machine != "two" || s.Jobs[0].Result != "succeeded" {
		t.Fatalf("history %+v", s.Jobs)
	}
	if _, err := os.Stat(two.Data("runner", "runs", job.Run)); err == nil {
		t.Fatal("the job's folder stayed")
	}

	// Cancelled before it began: only the runner without a job goes.
	job = Job{Run: runs[1].ID, Repo: "me/app", Name: "test", Start: time.Now()}
	g.tell(t, w, "app", news{Jobs: 1, Started: []Job{job}})
	w.Wait("the idle runner to go", func() bool { _, runs = state(t, hub, "app"); return len(runs) == 1 })
	time.Sleep(3 * settle)
	if _, runs = state(t, hub, "app"); len(runs) != 1 || runs[0].ID != job.Run {
		t.Fatalf("the wrong runner went: %+v", runs)
	}
}

func testBrokenMachineIsLeftAlone(t *testing.T) {
	t.Parallel()
	g := &hubtest{}
	w, hub, _ := network(t, g)
	save(t, hub, settings.Runner{Name: "app", Repo: "me/app", Label: "lynk", Most: 1}, "broken")
	w.Wait("runner settings on workers", func() bool {
		looks := hub.Looks()
		rev := hub.Settings().Rev
		return looks["two"].Rev == rev && looks["three"].Rev == rev
	})
	g.tell(t, w, "app", news{Jobs: 1})
	w.Wait("another machine to take it", func() bool { _, runs := state(t, hub, "app"); return len(runs) == 1 && runs[0].Machine == "three" })
}

func TestPublicRepositoryNeedsConsent(t *testing.T) {
	fakeDocker(t)
	g := &hubtest{public: true}
	w, hub, _ := network(t, g)
	r := settings.Runner{Name: "app", Repo: "me/app", Label: "lynk", Most: 1}
	save(t, hub, r, "")
	w.Wait("a refusal", func() bool { s, _ := state(t, hub, "app"); return strings.Contains(s.Problem, "is public") })
	if g.say["app"] != nil {
		t.Fatal("it listens all the same")
	}
	r.System, r.Public = "mac", true
	if err := validate(r, hub.Settings()); err == nil {
		t.Fatal("strangers may run programs as the person")
	}
	r.System = ""
	save(t, hub, r, "")
	g.tell(t, w, "app", news{})

	// One that becomes public later loses its runner.
	g.mu.Lock()
	g.public = false
	g.mu.Unlock()
	save(t, hub, settings.Runner{Name: "mac", Repo: "me/phone", Label: "mac", Most: 1, System: "mac"}, "")
	g.tell(t, w, "mac", news{})
	g.mu.Lock()
	g.public = true
	g.mu.Unlock()
	w.Wait("the Mac to stop listening", func() bool {
		s, _ := state(t, hub, "mac")
		return !s.Listening && strings.Contains(s.Problem, "is public")
	})

	// Leaving an old label must keep the active one.
	for _, label := range []string{"lynk", "old"} {
		r.Label = label
		if err := hub.JSON(t.Context(), "one", "POST", "/runner/leave", r, nil); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(g.gone, []string{"me/app old"}) {
		t.Fatal(g.gone)
	}
	r.Name, r.Label = "again", "LYNK"
	if validate(r, hub.Settings()) == nil {
		t.Fatal("two runners would fight for the same jobs")
	}
}
