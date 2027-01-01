package page

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"maps"

	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/artifact"
	"github.com/getlynk/lynk/internal/artifact/store"
	viewer "github.com/getlynk/lynk/internal/artifact/web"
	"github.com/getlynk/lynk/internal/cron"
	"github.com/getlynk/lynk/internal/hook"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/runner"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/simulator"
	"github.com/getlynk/lynk/internal/site"
	"github.com/getlynk/lynk/internal/t3"
	"github.com/getlynk/lynk/internal/work"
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
	p.picture = demoScreen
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

// A made-up screen: a sky, and a few rows of apps.
func demoScreen(_ context.Context, _ *node.Node, _, name string) ([]byte, error) {
	w, h := 332, 720
	if name == "checkout" { // an iPhone Duo is wider
		w = 494
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		draw.Draw(img, image.Rect(0, y, w, y+1), image.NewUniform(color.RGBA{uint8(40 + len(name)*12), uint8(90 + y/8), uint8(200 - y/6), 255}), image.Point{}, draw.Src)
	}
	for i := range 16 {
		at := image.Pt(28+i%4*(w-28)/4, 120+i/4*96)
		draw.Draw(img, image.Rectangle{at, at.Add(image.Pt(48, 48))}, image.NewUniform(color.RGBA{uint8(250 - i*9), uint8(120 + i*8), uint8(90 + i*10), 255}), image.Point{}, draw.Src)
	}
	var b bytes.Buffer
	err := jpeg.Encode(&b, img, nil)
	return b.Bytes(), err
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
		facts := machine.Facts{System: "Linux", Model: "Mini PC", Processor: "Example 7", Cores: 8, Arch: "amd64", Memory: 16 << 30, MemFree: 10 << 30, Disk: 256 << 30, DiskFree: 85 << 30, Busy: 0.22, Since: now.Add(-time.Hour), T3: t3.Status{Running: !setup}, Groups: map[string]machine.Fits{}, Tools: map[string]machine.Tool{"Git": {OK: true, Version: "2.48"}}, Threads: []t3.Running{{ID: "runner", Title: "Check the orchard reports", Since: now}}, Programs: []machine.Program{{Name: "Editor", Memory: 1 << 30}}}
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
			add("agents", notify.Told{})
		}
		if i == 1 {
			held := simulator.Held{ID: "A1", Name: "checkout", Machine: name, Device: "iPhone Duo", System: "27.3", By: "studio", Until: now.Add(3 * time.Hour),
				Thread: simulator.Thread{ID: "t1", Title: "Pay with one tap", Link: "t3-thread://v1/t1", Machine: name}}
			off := simulator.Held{ID: "A2", Name: "tasting", Machine: name, Device: "iPhone 18 Pro", System: "27.3", By: "page", Until: now.Add(25 * time.Minute)}
			starts := simulator.Held{ID: "A3", Name: "orders", Machine: name, Device: "iPhone 18 Pro", System: "27.3", By: "page", Until: now.Add(2 * time.Hour), X86Sim: true, Starting: true}
			add("simulators", simulator.Told{Systems: map[string][]string{"27.3": {"iPhone 18 Pro", "iPhone Duo"}, "26.5": {"iPhone 17"}}, Held: []simulator.Held{held, off, starts}})
			ios := "com.apple.CoreSimulator.SimRuntime.iOS-27-3"
			add("servers", project.Servers{Running: []project.Server{
				{Name: "checkout", Kind: "simulator", Command: ios, Can: []string{"stop", "open"}},
				{Name: "iPhone 17", Kind: "simulator", Command: ios, Can: []string{"stop", "open"}},
				{Name: "iPad mini", Kind: "simulator", Command: ios, Note: "protected"}, // nothing can be done with it
				{Name: "Pixel_9", Kind: "simulator", Command: "Android emulator", Can: []string{"stop"}},
				{Name: "greenhouse-5173", Kind: "dev", Project: "greenhouse", Command: "npm run dev", Ports: []int{5173}, Memory: 210 << 20, Can: []string{"stop", "move", "logs"}},
				{Name: "application.com.example.notes.38841.38849", Kind: "service", Command: "notes", Ports: []int{7265}, Can: []string{"stop"}},
				{Name: "com.apple.rapportd", Kind: "service", Command: "com.apple.rapportd", Ports: []int{49156}, Note: "protected"},
			}})
		}
		if i == 0 {
			add("simulators", simulator.Told{Waiting: []simulator.Waiting{{Ask: simulator.Ask{Name: "basket", Device: "iPhone Duo"}, Why: "studio: too little free memory"}, {Ask: simulator.Ask{Name: "orders"}, Machine: "studio"}}})
			add("servers", project.Servers{Running: []project.Server{
				{Name: "orchard", Kind: "dev", Project: "orchard", Command: "go run .", Ports: []int{3030}, Memory: 64 << 20, Can: []string{"stop", "move", "logs"}},
				{Name: "irrigation.service", Kind: "service", Command: "irrigation.service", Ports: []int{4317, 4318}, Memory: 120 << 20, Can: []string{"stop", "logs"}},
				{Name: "greenhouse-postgres-1", Kind: "container", Project: "greenhouse", Command: "postgres", Ports: []int{5433}, Can: []string{"stop", "logs"}},
				{Name: "lynk-orchard-web-k2m4-1", Kind: "container", Project: "lynk-orchard", Command: "orchard", Ports: []int{41353}, Can: []string{"stop", "logs"}},
				{Name: "lynk-db-greenhouse", Kind: "container", Command: "postgres", Ports: []int{40167}, Can: []string{"stop", "logs"}},
			}, Stopped: []project.Server{{Name: "greenhouse-4000", Kind: "dev", Project: "greenhouse", Command: "npm start", Ports: []int{4000}, Can: []string{"start", "rm"}}}})
			add("projects", project.Projects{"orchard": {Dir: "code/orchard", Branch: "main", Ahead: 2}, "greenhouse": {Dir: "code/greenhouse", Branch: "main", Ahead: 1, Behind: 53, Changed: 2}})
			add("env", project.Env{"orchard": {Shared: 3, Missing: []string{"REGION"}}})
			add("databases", project.Databases{"orchard": {{Name: "lynk_named_spring_copy", Size: 12 << 20, From: now}, {Name: "lynk_tree_test", For: "/demo/worktrees/harvest", Dir: "worktrees/harvest", From: now}, {Name: "lynk_base", From: now}}})
			add("agents", notify.Told{
				{Key: "runner/phone", Do: "tell", Started: now, Thread: "runner", Link: "t3-thread://v2/hub/runner"},
				{Key: "cron/orchard-monthly-production-report-01", Run: "failed", Do: "tell", Finished: true, Started: now.Add(-4 * time.Hour), Thread: "monthly", Link: "t3-thread://v2/hub/monthly"},
			})
			add("crons", cron.Told{
				"daily-report":                         {Next: now.Add(time.Hour), Last: []cron.Run{{ID: "last", Start: now.Add(-time.Hour), End: now, By: "schedule"}}},
				"orchard-monthly-production-report-01": {Next: now.Add(20 * time.Hour), Last: []cron.Run{{ID: "failed", Start: now.Add(-4 * time.Hour), End: now.Add(-4 * time.Hour), Duration: 51 * time.Second, Exit: 1, By: "schedule", Tail: "Reading 14 orchards\nconnect weather.example.test: connection refused\nexit status 1"}}},
			})
			if !setup {
				add("hooks", hook.Told{
					"deploy-orchard": {Waiting: 1, Last: []hook.Run{
						{ID: "latest", Delivery: "<b>push-42</b>", Via: hook.Domain, Arrived: now.Add(-time.Minute), Start: now.Add(-time.Minute), End: now.Add(-50 * time.Second), Try: 1},
						{ID: "prior", Delivery: "push-41", Via: hook.Domain, Start: now.Add(-time.Hour), End: now.Add(-time.Hour + time.Second), Try: 1, Exit: 1},
					}},
					"weather": {},
				})
				add("hook-gateway", map[string]string{"private": "The private address does not answer."})
				add("received", hook.Received{"deploy": {
					Refused: 1, LastRefused: now.Add(-time.Hour), WhyRefused: "wrong signature",
					Left: 3, LastLeft: now.Add(-5 * time.Minute), WhyLeft: "did not match --only", LastPing: now.Add(-2 * time.Hour),
				}})
				add("tasks", []store.TaskInfo{{Task: "draft-reply", Key: "order-17", Site: "orchard", Status: "done", Machine: "hub", Made: now.Add(-time.Minute), Link: "t3-thread://v2/hub/draft"}})
				add("work", work.Told{
					{Key: "harvest/check-42", Project: "orchard", Machine: "hub", Attempt: 1, Status: "completed", Made: now.Add(-time.Hour), Ended: now.Add(-time.Minute), Base: "e00a433", Commit: "b340ca1", Link: "t3-thread://v2/hub/harvest", Dir: "worktrees/harvest", By: "studio"},
					{Key: "weather-review", Project: "orchard", Machine: "studio", Attempt: 1, Status: "unconfirmed", Problem: "T3 Code on studio did not confirm the start.", Made: now, Base: "b340ca1", Isolated: true},
				})
			}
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
			add("projects", project.Projects{"orchard": {Dir: "code/orchard", Problem: "missing or different repository"}, "greenhouse": {Dir: "code/greenhouse", Branch: "main", Behind: 4, Changed: 1}})
			add("sites", site.Told{"orchard": {Progress: &site.Progress{Action: "Receiving", Files: 1200, TotalFiles: 3000, Bytes: 1.2e9, TotalBytes: 4e9}}})
		}
		d.reports[name] = look
	}
	if !setup {
		f["tasks/draft-reply.yaml"] = settings.Encode(settings.Task{Kind: "text", Sites: []string{"orchard"}, Timeout: "20m", ADay: 50})
		f["tasks/draft-reply.md"] = "Draft a short reply about the order. Use only facts from the order."
		f["hooks/deploy-orchard.yaml"] = settings.Encode(settings.Hook{ID: "deploy", On: "hub", Project: "orchard", Command: "set -e\n./deploy", Verify: "github", Via: hook.Domain, Only: []string{"ref=refs/heads/main"}, Queue: "latest", Timeout: "10m"})
		f["hooks/deploy-orchard.md"] = "# Publish the orchard\nA push to main rebuilds the orchard site. If the build fails, check the output and repeat the delivery."
		f["hooks/weather.yaml"] = settings.Encode(settings.Hook{ID: "weather", On: "hub", Command: "./weather", Verify: "url", Paused: true})
		f["hooks/weather.md"] = "Record a weather reading from the garden. If it fails, check the station before repeating the delivery."
		f["posthog/orchard.yaml"] = settings.Encode(settings.PostHog{Project: 42, Host: "https://eu.posthog.com"})
		f["projects/orchard.yaml"] = settings.Encode(project.Project{Database: &project.Database{Key: "DB_URL"}, Live: true, Services: []project.Service{{Name: "Orchard API", Port: 3030}}, Repo: "garden/orchard", Dir: "code/orchard"})
		f["projects/greenhouse.yaml"] = settings.Encode(project.Project{Repo: "garden/greenhouse", Dir: "code/greenhouse"})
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
	a := slices.DeleteFunc(slices.Clone(c.Argv), func(s string) bool { return s == "--json" })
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
	case "machine watch":
		if name == "fix" {
			fmt.Fprintln(out, "An agent is on it\nt3-thread://v2/studio/reports")
			return 0, nil
		}
	case "task add", "task set", "task start", "task stop", "task rm":
		x, _ := f.Task(name)
		base := "tasks/" + name
		if a[1] == "rm" {
			delete(f.Data, base+".yaml")
			delete(f.Data, base+".md")
			break
		}
		if a[1] == "start" || a[1] == "stop" {
			x.Paused = a[1] == "stop"
		} else {
			x.Kind, x.Project, x.Timeout, x.Model, x.Shape = value("--kind"), value("--project"), value("--timeout"), value("--model"), strings.TrimPrefix(value("--shape"), "json:")
			x.ADay, _ = strconv.Atoi(value("--a-day"))
			x.Sites = nil
			for i, arg := range a[:len(a)-1] {
				if arg == "--site" && a[i+1] != "" {
					x.Sites = append(x.Sites, a[i+1])
				}
			}
			f.Data[base+".md"] = string(text)
		}
		f.Data[base+".yaml"] = settings.Encode(x)
	case "task run":
		report := d.reports["hub"]
		var recent []store.TaskInfo
		report.Part("tasks", &recent)
		recent = append([]store.TaskInfo{{Task: name, Key: value("--key"), Status: "done", Machine: "hub", Made: time.Now(), By: "demo", Link: "t3-thread://v2/hub/example"}}, recent...)
		report.Parts = maps.Clone(report.Parts)
		report.Parts["tasks"], _ = json.Marshal(recent)
		d.reports["hub"] = report
		jsonOut(map[string]string{"text": "Your order will be ready on Friday."})
	case "hook add", "hook set", "hook stop", "hook start", "hook move", "hook public", "hook private", "hook rm":
		x, _ := f.Hook(name)
		base := "hooks/" + name
		switch a[1] {
		case "add":
			x.ID, x.On = name, value("--on")
			if x.On == "" {
				x.On = "hub"
			}
			if slices.Contains(a, "--public") {
				x.Via = hook.Domain
			}
			fallthrough
		case "set":
			if value("--readme") == "-" {
				x.Command, x.Dir, x.Project, x.Timeout = a[len(a)-1], value("--dir"), value("--project"), value("--timeout")
				x.Verify, x.Queue, x.OnFail = value("--verify"), value("--queue"), value("--on-fail")
				x.Only = nil
				for i, arg := range a[:len(a)-1] {
					if arg == "--only" && a[i+1] != "" {
						x.Only = append(x.Only, a[i+1])
					}
				}
				f.Data[base+".md"] = string(text)
			}
		case "move":
			x.On = a[3]
		case "public":
			x.Via = hook.Domain
		case "private":
			x.Via = hook.Private
		case "stop", "start":
			x.Paused = a[1] == "stop"
		}
		f.Data[base+".yaml"] = settings.Encode(x)
		if a[1] == "rm" {
			delete(f.Data, base+".yaml")
			delete(f.Data, base+".md")
			fmt.Fprintf(out, "Removed %s, its readme and secret. History stays on %s.\n", name, x.On)
			break
		}
		made := (a[1] == "add" || slices.Contains(a, "--new-secret")) && value("--secret-file") == ""
		if made && x.Verify == "url" && !slices.Contains(c.Argv, "--json") {
			fmt.Fprintln(out, hook.Address(f, x, "demo-only"))
		} else {
			fmt.Fprintln(out, hook.Address(f, x, ""))
			if made && !slices.Contains(c.Argv, "--json") {
				fmt.Fprintln(out, "Secret (shown once)  demo-only")
			}
		}
	case "hook show":
		fmt.Fprint(out, "x-event: <b>push</b>\n\n<p>orchard</p>")
	case "hook logs", "hook run":
		fmt.Fprintln(out, "<strong>Deploy complete</strong>")
	case "work show", "work retry", "work rm":
		report := d.reports["hub"]
		var tasks work.Told
		report.Part("work", &tasks)
		for i, w := range tasks {
			if w.Key != name {
				continue
			}
			switch a[1] {
			case "show":
				jsonOut(map[string]any{"work": w, "attempts": []work.Work{w}})
				return 0, nil
			case "retry":
				tasks[i].Attempt++
				tasks[i].Status = "running"
				tasks[i].Problem = ""
			case "rm":
				tasks = slices.Delete(tasks, i, i+1)
			}
			report.Parts = maps.Clone(report.Parts)
			report.Parts["work"], _ = json.Marshal(tasks)
			d.reports["hub"] = report
			break
		}
	case "posthog add":
		if len(text) == 0 || value("--key-file") != "-" || slices.Contains(a, string(text)) {
			return 1, fmt.Errorf("expected a key on standard input")
		}
		host := value("--host")
		if host == "" {
			host = "https://" + value("--region") + ".posthog.com"
		}
		id, _ := strconv.Atoi(value("--id"))
		f.Data["posthog/"+name+".yaml"] = settings.Encode(settings.PostHog{Project: id, Host: host})
	case "posthog show":
		fmt.Fprintln(out, "Query access works.")
	case "posthog rm":
		delete(f.Data, "posthog/"+name+".yaml")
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
		x := site.Site{Name: name, On: "hub", Kind: "static", Port: 9090, Version: 1, Password: "demo"}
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
