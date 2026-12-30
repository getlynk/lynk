package page

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/cron"
	"github.com/getlynk/lynk/internal/hook"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/site"
	"github.com/getlynk/lynk/internal/status"
)

type order struct {
	Copy    string   `json:"copy,omitempty"`
	Project string   `json:"project,omitempty"`
	Machine string   `json:"machine"`
	Argv    []string `json:"argv"`
	Stdin   string   `json:"stdin"`
}

type summary struct {
	ID      string    `json:"id"`
	Machine string    `json:"machine"`
	Command string    `json:"command"`
	Started time.Time `json:"started"`
	Exit    *int      `json:"exit,omitempty"`
}

type job struct {
	mu sync.Mutex
	summary
	news         chan struct{}
	frames       []frame
	first, bytes int
}
type frame struct {
	Out  string `json:"out,omitempty"`
	Err  string `json:"err,omitempty"`
	Exit *int   `json:"exit,omitempty"`
}
type output struct {
	j      *job
	stderr bool
}

func (o output) Write(b []byte) (int, error) {
	f := frame{Out: string(b)}
	if o.stderr {
		f.Err, f.Out = f.Out, ""
	}
	o.j.send(f)
	return len(b), nil
}

// Keep a bounded tail for reconnects. A slow or closed tab never stalls the command.
func (j *job) send(f frame) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.frames = append(j.frames, f)
	j.bytes += len(f.Out) + len(f.Err)
	limit := 512 << 10
	if j.Command == "hook show" || j.Command == "site tools" {
		// A single delivery can have a 5 MB body, plus the headers.
		limit = 6 << 20
	}
	for (j.bytes > limit || len(j.frames) > 4096) && len(j.frames) > 1 {
		j.bytes -= len(j.frames[0].Out) + len(j.frames[0].Err)
		j.frames[0] = frame{}
		j.frames = j.frames[1:]
		j.first++
	}
	j.Exit = f.Exit
	close(j.news)
	j.news = make(chan struct{})
}
func (j *job) stream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("X-Accel-Buffering", "no")
	enc := json.NewEncoder(w)
	if enc.Encode(map[string]string{"id": j.ID}) != nil {
		return
	}
	pos := 0
	for {
		j.mu.Lock()
		news, first := j.news, j.first
		frames := slices.Clone(j.frames[max(0, pos-first):])
		j.mu.Unlock()
		if pos < first {
			if enc.Encode(frame{Err: "Earlier output was trimmed.\n"}) != nil {
				return
			}
			pos = first
		}
		for _, f := range frames {
			if enc.Encode(f) != nil || f.Exit != nil {
				return
			}
			pos++
		}
		if http.NewResponseController(w).Flush() != nil {
			return
		}
		select {
		case <-news:
		case <-r.Context().Done():
			return
		}
	}
}
func (p *page) replay(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	for _, j := range p.jobs {
		if j.ID == r.PathValue("id") {
			p.mu.Unlock()
			j.stream(w, r)
			return
		}
	}
	p.mu.Unlock()
	http.NotFound(w, r)
}

// Secrets, deliveries and their output go only to the tab that asked.
func keepJob(argv []string) bool {
	if slices.Contains(argv, "--password") || argv[0] == "help" || argv[1] == "help" {
		return false
	}
	switch strings.Join(argv[:2], " ") {
	case "task run", "task show", "admin settings", "cron logs", "hook add", "hook logs", "hook run", "simulator pass", "site call", "site tools":
		return false
	case "hook set":
		return !slices.Contains(argv, "--new-secret")
	case "hook show":
		return !slices.ContainsFunc(argv, func(arg string) bool {
			return arg == "--id" || strings.HasPrefix(arg, "--id=")
		})
	}
	return true
}

func (p *page) start(w http.ResponseWriter, r *http.Request) {
	var o order
	// Leave room for a 5 MB hook body and JSON escaping.
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 12<<20))
	dec.DisallowUnknownFields()
	if dec.Decode(&o) != nil || dec.Decode(new(any)) != io.EOF || len(o.Argv) < 2 || settings.GoodName(o.Argv[0]) != nil || settings.GoodName(o.Argv[1]) != nil {
		http.Error(w, "Give a LYNK command and its arguments.", 400)
		return
	}
	if o.Machine == "" {
		o.Machine = p.d.Name
	}
	looks := p.looks()
	check := func(name string) bool {
		l, ok := looks[name]
		return ok && !l.Away && settings.GoodName(name) == nil
	}
	if !check(o.Machine) {
		node.Reject(w, node.ErrAway, http.StatusServiceUnavailable)
		return
	}
	for i, a := range o.Argv {
		if a == "--" {
			break
		}
		if a == "--on" && i+1 < len(o.Argv) {
			a = "--on=" + o.Argv[i+1]
		}
		if name, yes := strings.CutPrefix(a, "--on="); yes && !check(name) {
			node.Reject(w, node.ErrAway, http.StatusServiceUnavailable)
			return
		}
	}
	call := node.Call{Argv: o.Argv, By: "page"}
	if o.Project != "" {
		item, err := project.Get(p.files(), o.Project)
		if err != nil || settings.GoodName(o.Project) != nil {
			http.Error(w, "Unknown project.", 400)
			return
		}
		call.Dir = item.Dir
		if call.Dir == "" {
			call.Dir = "code/" + item.Name
		}
		if o.Copy != "" {
			var db project.Databases
			call.Dir = ""
			l := looks[o.Machine]
			if len(o.Argv) == 2 && o.Argv[0] == "db" && (o.Argv[1] == "reset" || o.Argv[1] == "rm") && l.Part("databases", &db) {
				for _, copy := range db[o.Project] {
					if copy.Name == o.Copy && copy.For != "" && !(copy.Main && item.Live) {
						call.Dir = copy.Dir
					}
				}
			}
		}
		if !filepath.IsLocal(call.Dir) {
			http.Error(w, "Choose a project under the home folder.", 400)
			return
		}
	}
	j := &job{summary: summary{ID: rand.Text(), Command: strings.Join(o.Argv[:2], " "), Machine: o.Machine, Started: time.Now()}, news: make(chan struct{})}
	p.mu.Lock()
	if len(p.jobs) >= 40 {
		for i, old := range p.jobs {
			old.mu.Lock()
			done := old.Exit != nil
			old.mu.Unlock()
			if done {
				p.jobs = slices.Delete(p.jobs, i, i+1)
				break
			}
		}
	}
	if len(p.jobs) >= 40 {
		p.mu.Unlock()
		http.Error(w, "Too many commands running.", 429)
		return
	}
	if keepJob(o.Argv) {
		p.jobs = append(p.jobs, j)
	}
	p.mu.Unlock()
	p.d.Changed()
	go func() {
		code, err := p.run(p.ctx, o.Machine, call, strings.NewReader(o.Stdin), output{j, false}, output{j, true})
		if err != nil {
			j.send(frame{Err: err.Error()})
			code = 1
		}
		j.send(frame{Exit: &code})
		p.d.Changed()
	}()
	j.stream(w, r)
}

func (p *page) snapshot() map[string]any {
	f := p.files()
	n := f.Network()
	n.TelemetryID = ""
	channels := map[string]bool{"ntfy": n.Notify.Ntfy != "", "webhook": n.Notify.Webhook != ""}
	n.Notify.Ntfy, n.Notify.Webhook = "", ""
	var jobs []summary
	p.mu.Lock()
	for _, j := range p.jobs {
		j.mu.Lock()
		jobs = append(jobs, j.summary)
		j.mu.Unlock()
	}
	p.mu.Unlock()
	sites := site.All(f)
	addresses := map[string]string{}
	protected := map[string]bool{}
	for _, s := range sites {
		addresses[s.Name] = site.Address(f, s)
		protected[s.Name] = s.Password != ""
	}
	var projects []project.Project
	for _, name := range f.Names("projects") {
		if item, err := project.Get(f, name); err == nil {
			projects = append(projects, item)
		}
	}
	descriptions := map[string]string{}
	for _, item := range sites {
		if item.Backup != nil && item.Backup.When != "" {
			descriptions[item.Backup.When], _ = cron.Describe(item.Backup.When)
		}
	}
	crons := f.Crons()
	for _, x := range crons {
		descriptions[x.When], _ = cron.Describe(x.When)
	}
	hooks := f.Hooks()
	hookAddresses := map[string]string{}
	for _, x := range hooks {
		hookAddresses[x.Name] = hook.Address(f, x, "")
	}
	var connections []settings.PostHog
	for _, name := range f.Names("posthog") {
		if conn, err := f.PostHog(name); err == nil {
			connections = append(connections, conn)
		}
	}
	runners := []map[string]any{}
	for _, r := range f.Runners() {
		runners = append(runners, map[string]any{"runner": r, "dockerfile": f.Data["runners/"+r.Name+".Dockerfile"]})
	}
	looks := p.looks()
	report := status.Inspect(f, looks, time.Now())
	return map[string]any{
		"fixes": report.Fixes, "muted": report.Muted, "next": report.Next,
		"runners": runners, "channels": channels, "network": n, "machines": f.Machines(), "looks": looks,
		"groups": settings.Groups, "sites": sites, "addresses": addresses, "passwords": protected,
		"projects": projects, "crons": crons, "descriptions": descriptions, "jobs": jobs, "rev": f.Rev, "origin": p.origin,
		"tasks": f.Tasks(), "hooks": hooks, "hookAddresses": hookAddresses, "posthog": connections,
		"proofs": map[string]string{
			"standard": "Standard Webhooks signature",
			"github":   "GitHub signature, JSON body",
			"url":      "Anyone with the full address",
		},
	}
}
func (p *page) state(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Has("when") {
		when := q.Get("when")
		zone := q.Get("zone")
		if _, err := time.LoadLocation(zone); err != nil {
			node.Reply(w, map[string]string{"field": "zone", "error": "Use a time zone such as Europe/London."})
			return
		}
		runs, err := cron.Next(when, zone, time.Now(), 5)
		if err != nil {
			node.Reply(w, map[string]string{"error": err.Error()})
			return
		}
		desc, _ := cron.Describe(when)
		local := make([]string, len(runs))
		for i, t := range runs {
			local[i] = t.Format("Jan 2, 15:04 MST")
		}
		node.Reply(w, map[string]any{"description": desc, "runs": runs, "local": local})
		return
	}
	state := p.snapshot()
	if r.URL.Query().Get("place") == "crons" {
		choice, err := p.place(r.Context(), p.d.Node, machine.Need{Group: "crons"})
		if err != nil {
			choice.Why = err.Error()
		}
		state["choice"] = choice
	}
	node.Reply(w, state)
}
func (p *page) events(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	for {
		news := p.d.News()
		b, err := json.Marshal(p.snapshot())
		if err != nil {
			return
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil || http.NewResponseController(w).Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-news:
			time.Sleep(80 * time.Millisecond)
		case <-time.After(20 * time.Second):
		}
	}
}

var updatePoll = time.Second

// A normal /run loses its child when the daemon restarts. Use the daemon's
// detached worker for updates, leaving the machine serving this page until last.
func pageRunner(d *node.Daemon) func(context.Context, string, node.Call, io.Reader, io.Writer, io.Writer) (int, error) {
	return func(ctx context.Context, target string, call node.Call, in io.Reader, out, errs io.Writer) (int, error) {
		a := call.Argv
		if len(a) < 2 || a[0] != "admin" || a[1] != "update" || slices.ContainsFunc(a[2:], func(s string) bool { return s != "--all" && s != "--back" }) {
			return d.Run(ctx, target, call, in, out, errs)
		}
		path := "/machine/update"
		if slices.Contains(a, "--back") {
			path += "?back"
		}
		machines := []string{}
		if slices.Contains(a, "--all") {
			target = d.Name
			for _, m := range d.Settings().Names("machines") {
				if m != target {
					machines = append(machines, m)
				}
			}
		}
		code := 0
		for _, m := range append(machines, target) {
			var result struct {
				ID, Text, Error string
				Done            bool
			}
			if err := d.JSON(ctx, m, "POST", path, nil, &result); err != nil || len(result.ID) != 32 {
				fmt.Fprintf(errs, "%s could not start the update.\n", m)
				code = 3
				continue
			}
			fmt.Fprintf(out, "%s · LYNK restarts…\n", m)
			id := result.ID
			deadline := time.Now().Add(12 * time.Minute)
			for !result.Done && time.Now().Before(deadline) {
				select {
				case <-ctx.Done():
					return 1, ctx.Err()
				case <-time.After(updatePoll):
				}
				if d.JSON(ctx, m, "GET", "/machine/update/"+id, nil, &result) != nil || result.ID != id {
					result.Done = false
				}
			}
			if !result.Done {
				fmt.Fprintf(errs, "No update result from %s.\n", m)
				code = 3
			} else if result.Error != "" {
				fmt.Fprintln(errs, result.Error)
				code = 3
			} else {
				fmt.Fprintln(out, result.Text)
			}
		}
		return code, nil
	}
}
