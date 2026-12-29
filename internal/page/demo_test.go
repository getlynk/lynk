package page

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"

	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/artifact"
	"github.com/getlynk/lynk/internal/artifact/store"
	viewer "github.com/getlynk/lynk/internal/artifact/web"
	"github.com/getlynk/lynk/internal/cron"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/runner"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/site"
	"github.com/getlynk/lynk/internal/t3"
)

func TestDemo(t *testing.T) {
	if testing.Short() {
		t.Skip("runs before a release")
	}
	mode := os.Getenv("LYNK_PAGE_DEMO")
	if mode == "" {
		t.Skip("set LYNK_PAGE_DEMO=serve or browser")
	}
	t.Setenv("HOME", t.TempDir())
	origin := serveDemo(t, mode == "setup")
	if mode == "browser" {
		cmd := exec.CommandContext(t.Context(), "node", "browser.cjs", origin, serveDemo(t, true))
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		return
	}
	fmt.Println("Demo", origin)
	ctx, stop := signal.NotifyContext(t.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
}
func serveDemo(t *testing.T, setup bool) string {
	p := fixture(t)
	controls, content := testServer(t), testServer(t)
	p.origin, p.content = "http://"+controls.Listener.Addr().String(), "http://"+content.Listener.Addr().String()
	p.who = func(context.Context, string) (string, string, error) { return "demo", "", nil }
	d := demoData(p, setup)
	p.files = d.settings
	p.place = func(context.Context, *node.Node, machine.Need) (machine.Choice, error) {
		return machine.Choice{Machine: "hub", Why: "The hub has the most free space."}, nil
	}
	p.looks = d.looks
	p.run = d.command
	controls.Config.Handler, content.Config.Handler = p.handlers(demoStore(t, p))
	controls.Start()
	content.Start()
	t.Cleanup(func() {
		controls.CloseClientConnections()
		content.CloseClientConnections()
		controls.Close()
		content.Close()
	})
	return p.origin
}

// Use real signed addresses, version comparisons and search in the disposable store.
func demoStore(t *testing.T, p *page) *artifact.Service {
	service, _ := demoArtifact(t, p)
	return service
}

func demoArtifact(t *testing.T, p *page) (*artifact.Service, string) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(t.TempDir())
	check(err)
	db.MinFree = 0
	t.Cleanup(func() { db.Close() })
	who, err := db.Writer(ctx, "demo", true)
	check(err)
	check(db.SetPublicURL(ctx, who, p.origin))
	var id string
	for _, colour := range []string{"blue", "green"} {
		text := "# Orchard notes\n\nThe early plums are " + colour + "."
		digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(text)))
		check(db.Put(ctx, who.Space, digest, strings.NewReader(text)))
		item, _, err := db.Publish(ctx, who, id, store.Draft{Entry: "notes.md", Title: "Orchard notes", Files: []store.File{{Path: "notes.md", Digest: digest}}})
		check(err)
		id = item.ID
	}
	h := viewer.New(db)
	h.ContentURL = p.content
	return &artifact.Service{Content: h.Content(), API: h.Handler()}, id
}

type demo struct {
	mu      sync.Mutex
	files   settings.Files
	reports map[string]node.Look
	d       *node.Daemon
}

func demoData(p *page, setup bool) *demo {
	d := &demo{d: p.d, files: settings.Files{Data: map[string]string{}}, reports: map[string]node.Look{}}
	f := d.files.Data
	f["network.yaml"] = settings.Encode(settings.Network{Name: "Garden", Hub: "hub", Zone: "UTC", Gateway: "hub", Domain: "garden.example.test"})
	now := time.Now()
	for i, name := range []string{"hub", "studio", "away"} {
		if setup && i > 0 {
			break
		}
		f["machines/"+name+".yaml"] = settings.Encode(settings.Machine{Name: name, Address: fmt.Sprintf("100.64.0.%d", i+1), Host: name + ".example.test", T3: name, AlwaysOn: i == 0, About: "Use for builds and tests."})
		facts := machine.Facts{System: "Linux", Model: "Mini PC", Processor: "Example 7", Cores: 8, Arch: "amd64", Memory: 16 << 30, MemFree: 10 << 30, Disk: 256 << 30, DiskFree: 85 << 30, Busy: 0.22, Since: now.Add(-time.Hour), T3: t3.Status{Running: !setup}, Groups: map[string]machine.Fits{}, Tools: map[string]machine.Tool{"Git": {OK: true, Version: "2.48"}}, Threads: []t3.Running{{Title: "Check the orchard reports", Since: now}}, Programs: []machine.Program{{Name: "Editor", Memory: 1 << 30}}}
		for _, group := range settings.Groups {
			facts.Groups[group] = machine.Fits{Can: true, Use: i == 0, Set: "auto", Why: "tools ready and always on"}
		}
		facts.Groups["ios"] = machine.Fits{Why: "needs xcode. Requires macOS and Xcode."}
		look := node.Look{Machine: name, At: now, Version: "v1.3.0", Away: i == 2, Parts: map[string]json.RawMessage{}}
		add := func(k string, v any) { look.Parts[k], _ = json.Marshal(v) }
		if setup {
			_ = json.Unmarshal([]byte(`{"steps":[{"name":"T3 service","why":"Keep T3 running after the terminal closes.","command":"t3 service install","unattended":true},{"name":"GitHub","command":"gh auth login","why":"Sign in to fetch private projects."}]}`), &facts)
		}
		add("machine", facts)
		groups := []machine.Watched{{Name: "reports", OK: true, Running: 3, Count: 3}}
		if i == 1 {
			groups = []machine.Watched{{Name: "reports", Running: 2, Count: 3, Down: []machine.Down{{Name: "reports-weekly.service", What: "exit-code", Since: now.Add(-2 * time.Hour), Service: true}, {Name: "Plum forecast", What: "stopped by its own check", Detail: "two sources differ", Since: now.Add(-26 * time.Hour)}}}}
		}
		if !setup {
			add("watched", groups)
		}
		if i == 0 {
			add("servers", project.Servers{Running: []project.Server{{Name: "orchard", Kind: "dev", Command: "go run .", Ports: []int{3030}, Can: []string{"stop", "move", "logs"}}}})
			add("projects", project.Projects{"orchard": {Dir: "code/orchard", Branch: "main", Ahead: 2}})
			add("env", project.Env{"orchard": {Shared: 3, Missing: []string{"REGION"}}})
			add("databases", project.Databases{"orchard": {{Name: "lynk_named_spring_copy", Size: 12 << 20, From: now}, {Name: "lynk_tree_test", For: "/demo/worktrees/harvest", Dir: "worktrees/harvest", From: now}, {Name: "lynk_base", From: now}}})
			add("crons", cron.Told{"daily-report": {Next: now.Add(time.Hour), Last: []cron.Run{{ID: "last", Start: now.Add(-time.Hour), End: now, By: "schedule"}}}})
			job := runner.Job{Run: "orchard-k2m4", Machine: "hub", Repo: "garden/orchard", Name: "test", Workflow: "checks", Link: "https://github.com/garden/orchard/actions/runs/1", Start: now.Add(-time.Minute)}
			done := job
			done.Run, done.End, done.Result, done.Start = "orchard-a1b2", now.Add(-50*time.Minute), "succeeded", now.Add(-54*time.Minute)
			add("runners", runner.Told{Runs: []runner.Run{{ID: job.Run, Runner: "orchard", Machine: "hub", Since: job.Start, State: "running"}}, States: map[string]runner.State{
				"orchard": {Listening: true, Waiting: 1, Why: "2 at once is the limit", Jobs: []runner.Job{job, done}},
				"phone":   {Problem: "GitHub does not let hub manage runners of garden/phone. You must be an admin there."}}})
			var steps []site.Step
			for i, title := range []string{"Upload", "Build", "Start", "Check", "Switch"} {
				start := now.Add(time.Duration(i-5) * 2 * time.Second)
				steps = append(steps, site.Step{Name: title, State: "done", Start: start, End: start.Add(1150 * time.Millisecond)})
			}
			add("sites", site.Told{"orchard": {State: "live", DiskError: true, Checked: now, Took: 16, Cert: now.AddDate(0, 2, 0), Steps: steps, Schedule: "UTC 0 3 * * *", NextBackup: now.Add(3 * time.Hour), Env: []string{"REGION"}, Containers: []site.Container{{Service: "web", Memory: 64 << 20, Health: "healthy", Image: "orchard"}}, Versions: []site.Version{{N: 2, Commit: "b340ca1", At: now}, {N: 1, Commit: "e00a433", At: now.Add(-time.Hour)}}}})
		}
		if i == 1 {
			add("projects", project.Projects{"orchard": {Dir: "code/orchard", Problem: "missing or different repository"}})
			add("sites", site.Told{"orchard": {Progress: &site.Progress{Action: "Receiving", Files: 1200, TotalFiles: 3000, Bytes: 1.2e9, TotalBytes: 4e9}}})
		}
		d.reports[name] = look
	}
	if !setup {
		f["projects/orchard.yaml"] = settings.Encode(project.Project{Database: &project.Database{Key: "DB_URL"}, Live: true, Services: []project.Service{{Name: "Orchard API", Port: 3030}}, Repo: "garden/orchard", Dir: "code/orchard"})
		f["sites/orchard.yaml"] = settings.Encode(site.Site{On: "hub", Kind: "container", Port: 9080, Inner: 8080, Health: "/ready", Backup: &site.Backup{When: "0 3 * * *", To: "studio"}, Service: "web", Data: []site.Folder{{Host: "/demo/own/orchard", Inside: "/data"}}, Version: 2, Public: true})
		f["runners/orchard.yaml"] = settings.Encode(settings.Runner{Repo: "garden/orchard", Label: "lynk", Most: 2, Cores: 4, Memory: 8})
		f["runners/orchard.Dockerfile"] = "FROM lynk-runner\nRUN apt-get update && apt-get install -y ffmpeg\n"
		f["runners/phone.yaml"] = settings.Encode(settings.Runner{Repo: "garden/phone", Label: "lynk-mac", Most: 1, System: "mac", On: []string{"studio"}})
		for i := range 17 {
			name := "daily-report"
			if i != 0 {
				name = fmt.Sprintf("orchard-monthly-production-report-%02d", i)
			}
			f["crons/"+name+".yaml"] = settings.Encode(settings.Cron{On: "hub", When: "0 9 * * *", Zone: "UTC", Command: "make report", Paused: i > 10})
			f["crons/"+name+".md"] = "# Daily report\nRun this after the harvest."
		}
	}
	return d
}
func (d *demo) settings() settings.Files { d.mu.Lock(); defer d.mu.Unlock(); return d.files }
func (d *demo) looks() map[string]node.Look {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.reports)
}
func (d *demo) command(ctx context.Context, m string, c node.Call, in io.Reader, out, log io.Writer) (int, error) {
	a := c.Argv
	if a[1] == "move" && len(a) < 4 {
		return 2, fmt.Errorf("choose a destination machine")
	}
	value := func(flag string) string {
		if i := slices.Index(a, flag); i >= 0 && i+1 < len(a) {
			return a[i+1]
		}
		return ""
	}
	name := ""
	if len(a) > 2 {
		name = a[2]
	}
	text, _ := io.ReadAll(in)
	d.mu.Lock()
	defer d.mu.Unlock()
	f := d.files
	f.Data = maps.Clone(f.Data)
	n := f.Network()
	jsonOut := func(v any) { json.NewEncoder(out).Encode(v) }
	switch a[0] + " " + a[1] {
	case "cron add", "cron set", "cron stop", "cron start", "cron move", "cron rm":
		x, _ := f.Cron(name)
		base := "crons/" + name
		switch a[1] {
		case "add", "set":
			if renamed := value("--name"); renamed != "" {
				delete(f.Data, base+".md")
				delete(f.Data, base+".yaml")
				base = "crons/" + renamed
			}
			x.On = value("--on")
			if x.On == "" {
				x.On = "hub"
			}
			x.When, x.Zone, x.Command, x.Dir, x.Project, x.Timeout, x.OnFail, x.Missed = value("--when"), value("--zone"), a[len(a)-1], value("--dir"), value("--project"), value("--timeout"), value("--on-fail"), value("--missed")
			f.Data[base+".md"] = string(text)
		case "move":
			x.On = a[3]
		default:
			x.Paused = a[1] == "stop"
		}
		f.Data[base+".yaml"] = settings.Encode(x)
		if a[1] == "rm" {
			delete(f.Data, base+".yaml")
			delete(f.Data, base+".md")
		}
	case "machine set":
		x, _ := f.Machine(name)
		if k, v, ok := strings.Cut(value("--group"), "="); ok {
			if x.Groups == nil {
				x.Groups = map[string]string{}
			}
			x.Groups[k] = v
		}
		if slices.Contains(a, "--about") {
			x.About = value("--about")
		}
		if slices.Contains(a, "--always-on") {
			x.AlwaysOn = value("--always-on") == "on"
		}
		f.Data["machines/"+name+".yaml"] = settings.Encode(x)
	case "site publish":
		x := site.Site{Name: name, On: "hub", Kind: "static", Port: 9090, Version: 1}
		if slices.Contains(a, "--dry-run") {
			jsonOut(map[string]any{"plan": site.Plan{Site: x, Machine: "hub", Why: "Most free space", Found: []string{"Static files"}, Address: "https://hub.example.test:9090", Who: "Tailnet", Route: []site.Hop{{What: "Machine", Name: "hub"}}, Files: []site.Generated{{Name: "live.json", Text: "Static files"}}}})
			return 0, nil
		}
		fmt.Fprintln(log, "Checking the folder…")
		time.Sleep(250 * time.Millisecond)
		f.Data["sites/"+name+".yaml"] = settings.Encode(x)
	case "site env":
		if len(a) == 4 && a[3] == "-" && strings.Count(string(text), "=") == 2 {
			fmt.Fprintln(out, "Updated two keys.")
		} else if value("--rm") == "REGION" {
			fmt.Fprintln(out, "Removed REGION.")
		} else {
			return 1, fmt.Errorf("choose two keys or remove REGION")
		}
	case "site restore":
		if value("--copy") != "2026-02-14" {
			return 1, fmt.Errorf("expected older copy")
		}
		fmt.Fprintln(out, "Restored.")
	case "site show":
		jsonOut(map[string]any{"backups": []map[string]any{{"id": "2026-02-15", "time": "2026-02-15T03:00:00Z", "machine": "studio", "size": 52000000}, {"id": "2026-02-14", "time": "2026-02-14T03:00:00Z", "machine": "studio", "size": 51000000, "files": 1840}, {"id": "2026-02-13", "time": "2026-02-13T03:00:00Z", "machine": "studio", "size": 50000000, "damaged": true}},
			"copies": []map[string]any{{"machine": "hub", "path": "/demo/data/.lynk-before-20260214T100000.000000000Z", "size": 49000000, "at": "2026-02-14T10:00:00Z", "why": "restore"}, {"machine": "studio", "path": "/demo/moved-sites/orchard/.lynk-before-20260110T100000.000000000Z", "size": 31000000, "at": "2026-01-10T10:00:00Z", "why": "moved-sites"}, {"machine": "studio", "path": "/demo/own/orchard", "size": -1, "at": "0001-01-01T00:00:00Z", "why": "original data (kept)"}},
			"files":  map[string]string{"compose.json": "Isolated network"}})
		return 0, nil
	case "site stop", "site start", "site public", "site private", "site rm", "site move", "site rollback", "site keep":
		x, _ := site.Get(f, name)
		switch a[1] {
		case "stop":
			x.Stopped = time.Now()
		case "start":
			x.Stopped = time.Time{}
		case "public", "private":
			x.Public = a[1] == "public"
		case "move":
			x.On = a[3]
		case "rollback":
			x.Version = 1
		case "keep":
			x.Until = time.Time{}
		}
		path := "sites/" + name + ".yaml"
		f.Data[path] = settings.Encode(x)
		if a[1] == "rm" {
			delete(f.Data, path)
		}
	case "site domain":
		jsonOut(map[string]any{"record": "*.garden.example.test A 192.0.2.1", "text": []string{"DNS visible", "HTTPS ready"}})
		return 0, nil
	case "project add":
		f.Data["projects/"+value("--name")+".yaml"] = settings.Encode(project.Project{Repo: name, Dir: value("--dir")})
	case "admin history":
		jsonOut(map[string]any{"history": []settings.Past{{Rev: "abcd123", By: "Demo", Why: "Edit cron", At: time.Now().Format(time.RFC3339)}}})
		return 0, nil
	case "admin update":
		for machine, l := range d.reports {
			if !l.Away && (machine == m || slices.Contains(a, "--all")) {
				if !slices.Contains(a, "--back") {
					l.Version = "v1.4.0"
				} else if l.Version == "v1.2.0" {
					l.Version = "v1.3.0"
				} else {
					l.Version = "v1.2.0"
				}
				d.reports[machine] = l
			}
		}
		fmt.Fprintln(out, "LYNK restarts…")
	case "db reset", "db rm":
		if (name == "spring-copy" && c.Dir != "code/orchard") || (name == "" && c.Dir != "worktrees/harvest") || (name != "" && name != "spring-copy") {
			return 1, fmt.Errorf("wrong copy or directory")
		}
		fmt.Fprintln(out, "orchard  "+c.Dir)
	case "admin telemetry":
		enabled := name == "on"
		n.Telemetry = &enabled
	case "admin notify":
		if agent := value("--agent"); agent != "" {
			n.Agents.Off = agent == "none"
			if !n.Agents.Off {
				n.Agents.Diagnose = agent
				if agent == "default" {
					n.Agents.Diagnose = ""
				}
			}
		}
		if t3 := value("--t3"); t3 != "" {
			on := t3 == "on"
			n.Notify.T3 = &on
		}
	case "admin backup":
		if dest := value("--to"); dest != "" {
			n.Backup = dest
		}
		fmt.Fprintln(out, "Demo only. No files copied.")
	case "cron run", "cron logs", "site logs", "server logs":
		fmt.Fprintln(out, "Starting…")
		time.Sleep(150 * time.Millisecond)
		fmt.Fprintln(out, "Report complete.")
	default:
		fmt.Fprintln(out, "Demo only. No changes made.")
	}
	f.Data["network.yaml"] = settings.Encode(n)
	d.files = f
	if a[0] == "cron" && (a[1] == "add" || a[1] == "set") {
		fmt.Fprintf(out, "%s on hub, every day at 09:00 (%s), %s\n", name, value("--when"), value("--zone"))
	} else if a[0] == "machine" || a[0] == "site" || a[0] == "admin" {
		fmt.Fprintln(out, "Saved "+name)
	}
	return 0, nil
}
