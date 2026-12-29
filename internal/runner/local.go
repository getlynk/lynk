package runner

import (
	"cmp"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/settings"
)

//go:embed image/Dockerfile image/start.sh
var image embed.FS

const (
	baseImage = "lynk-runner"
	jitName   = "ACTIONS_RUNNER_INPUT_JITCONFIG" // the runner reads its one-time key here, so it is in no command line
)

type order struct {
	ID         string          `json:"id"`
	JIT        string          `json:"jit"`
	Runner     settings.Runner `json:"runner"`
	Dockerfile string          `json:"dockerfile"`
}

// worker is what every machine does: start a runner for one job, watch it, and clean up after it.
// The runners are not children of the daemon, so an update of LYNK interrupts no job.
type worker struct {
	d      *node.Daemon
	ctx    context.Context
	begin  func(context.Context, order) error
	news   chan struct{}
	mu     sync.Mutex
	own    map[string]Run // in preparation, or failed
	seen   []Run          // the last list
	listed time.Time
	saw    int // the turn it was made in
	turn   int // goes up when a list from before is no longer true
	swept  time.Time
	build  sync.Mutex
	fresh  map[string]time.Time // when an image was last renewed, or tried to
	pick   sync.Mutex           // one at a time looks for a free set of volumes
}

func newWorker(ctx context.Context, d *node.Daemon) *worker {
	w := &worker{d: d, ctx: ctx, news: make(chan struct{}, 1), own: map[string]Run{}, fresh: map[string]time.Time{}}
	w.begin = func(ctx context.Context, o order) error {
		if o.Runner.System == "mac" {
			return w.native(ctx, o)
		}
		return w.container(ctx, o)
	}
	return w
}

func (w *worker) tell() {
	select {
	case w.news <- struct{}{}:
	default:
	}
}

func (w *worker) serve(do func(context.Context, order) error) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		var o order
		if json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&o) != nil || !idName.MatchString(o.ID) {
			http.Error(rw, "invalid runner", 400)
			return
		}
		if err := do(r.Context(), o); err != nil {
			http.Error(rw, err.Error(), 500)
			return
		}
		node.Reply(rw, true)
	}
}

// start answers at once. Building the image can take minutes.
func (w *worker) start(_ context.Context, o order) error {
	if settings.GoodName(o.Runner.Name) != nil || o.JIT == "" {
		return errors.New("invalid runner")
	}
	run := Run{ID: o.ID, Runner: o.Runner.Name, Machine: w.d.Name, Since: time.Now(), State: "preparing", def: settings.Encode(o.Runner) + o.Dockerfile}
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.own[o.ID]; ok {
		return nil
	}
	w.own[o.ID] = run
	go func() {
		ctx, cancel := context.WithTimeout(w.ctx, 30*time.Minute)
		defer cancel()
		err := w.begin(ctx, o)
		w.mu.Lock()
		_, wanted := w.own[o.ID]
		delete(w.own, o.ID)
		if err != nil && wanted {
			w.fail(run, err.Error())
		}
		w.turn++
		w.mu.Unlock()
		if !wanted {
			_ = w.stop(w.ctx, o)
		}
		w.tell()
	}()
	w.tell()
	return nil
}

// fail remembers why, so that the hub leaves this machine alone for a while. The caller holds the lock.
func (w *worker) fail(run Run, why string) {
	run.State, run.Problem, run.Since = "failed", notify.Redact(strings.TrimSpace(why)), time.Now()
	w.own[run.ID] = run
	w.d.Log.Warn("a GitHub runner did not start", "runner", run.Runner, "error", run.Problem)
}

func (w *worker) stop(ctx context.Context, o order) error {
	w.mu.Lock()
	delete(w.own, o.ID)
	w.turn++
	w.mu.Unlock()
	defer w.tell()
	if found, err := w.end(o.ID); found {
		return err
	}
	_, err := docker.Output(ctx, w.d.Node, "rm", "-fv", baseImage+"-"+o.ID)
	if err != nil && strings.Contains(err.Error(), "No such container") {
		return nil
	}
	return err
}

// forget lets a machine try again after somebody changed the runner.
func (w *worker) forget(f settings.Files) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, r := range w.own {
		def, _ := f.Runner(r.Runner)
		if r.State == "failed" && settings.Encode(def)+f.Data["runners/"+r.Runner+".Dockerfile"] != r.def {
			delete(w.own, id)
		}
	}
}

// look lists the runners here and clears away the ones that ended.
func (w *worker) look(ctx context.Context) []Run {
	w.mu.Lock()
	busy := len(w.seen)+len(w.own) > 0
	turn := w.turn
	due := w.listed.IsZero() || turn != w.saw || time.Since(w.listed) > time.Minute || busy && time.Since(w.listed) >= beat
	w.mu.Unlock()
	if due {
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		runs := append(w.natives(), w.containers(c)...)
		cancel()
		w.mu.Lock()
		w.seen, w.listed, w.saw = runs, time.Now(), turn
		w.mu.Unlock()
	}
	if time.Since(w.swept) > time.Hour {
		w.swept = time.Now()
		go w.sweep(w.ctx) // Docker can take its time
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	out := slices.Clone(w.seen)
	for id, r := range w.own {
		if r.State == "failed" && time.Since(r.Since) > retry {
			delete(w.own, id)
			continue
		}
		if !slices.ContainsFunc(out, func(o Run) bool { return o.ID == id }) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b Run) int { return cmp.Or(a.Since.Compare(b.Since), strings.Compare(a.ID, b.ID)) })
	if out == nil {
		out = []Run{}
	}
	return out
}

func (w *worker) log(id string) string { return logFile(w.d.Node, id) }
func logFile(n *node.Node, id string) string {
	return n.State("runner-logs", id+".log")
}

// ended keeps what the runner wrote, and says whether it broke before it had a job.
func (w *worker) ended(run Run, exit int, output []byte) {
	_ = os.MkdirAll(w.d.State("runner-logs"), 0700)
	if output != nil {
		_ = node.WriteFile(w.log(run.ID), output)
	}
	if exit == 0 || strings.Contains(string(output), "Running job") {
		return
	}
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	w.mu.Lock()
	defer w.mu.Unlock()
	w.fail(run, "the runner ended before it had a job: "+strings.Join(lines[max(0, len(lines)-3):], " "))
}

// ---- Linux jobs, each in a container of its own ----------------------------------

func (w *worker) containers(ctx context.Context) []Run {
	if !w.hasDocker() {
		return nil
	}
	text, err := docker.Output(ctx, w.d.Node, "ps", "-a", "--no-trunc", "--filter", "label=lynk.run", "--format", `{{.State}} {{.Label "lynk.run"}} {{.Label "lynk.runner"}} {{.Label "lynk.since"}}`)
	if err != nil {
		w.mu.Lock()
		defer w.mu.Unlock()
		return slices.DeleteFunc(slices.Clone(w.seen), func(r Run) bool { return r.native }) // Docker is busy. They are not gone
	}
	var out []Run
	for line := range strings.Lines(text) {
		f := strings.Fields(line)
		if len(f) != 4 || !idName.MatchString(f[1]) {
			continue
		}
		since, _ := strconv.ParseInt(f[3], 10, 64)
		run := Run{ID: f[1], Runner: f[2], Machine: w.d.Name, Since: time.Unix(since, 0), State: "running"}
		if f[0] != "exited" && f[0] != "dead" {
			out = append(out, run)
			continue
		}
		name := baseImage + "-" + run.ID
		code, _ := docker.Output(ctx, w.d.Node, "inspect", "--format", "{{.State.ExitCode}}", name)
		exit, _ := strconv.Atoi(code)
		output, _ := docker.Command(ctx, w.d.Node, "logs", name).CombinedOutput()
		w.ended(run, exit, output)
		_, _ = docker.Output(ctx, w.d.Node, "rm", "-fv", name)
	}
	return out
}

// hasDocker: machines that never do such jobs are not asked every minute.
func (w *worker) hasDocker() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	f := w.d.Settings()
	return len(w.seen)+len(w.own) > 0 || w.listed.IsZero() || f.RunsJobs(w.d.Me())
}

func (w *worker) container(ctx context.Context, o order) error {
	n, r := w.d.Node, o.Runner
	if err := docker.Ready(ctx, n); err != nil {
		return err
	}
	tag, err := w.image(ctx, r.Name, o.Dockerfile)
	if err != nil {
		return err
	}
	size, err := docker.Output(ctx, n, "info", "--format", "{{.NCPU}} {{.MemTotal}}")
	if err != nil {
		return err
	}
	var cores int
	var memory int64
	if _, err = fmt.Sscan(size, &cores, &memory); err != nil {
		return fmt.Errorf("docker info on %s: %w", n.Name, err)
	}
	if memory < gigabytes(r.Memory) {
		return fmt.Errorf("a job may take %d GB, but Docker on %s has %d GB", r.Memory, n.Name, memory>>30)
	}
	if r.Cores > 0 {
		cores = min(cores, r.Cores)
	}
	args := []string{"run", "-d", "--name", baseImage + "-" + o.ID, "--hostname", o.ID, "-e", jitName,
		"--label", "lynk.run=" + o.ID, "--label", "lynk.runner=" + r.Name, "--label", "lynk.since=" + strconv.FormatInt(time.Now().Unix(), 10),
		"--cpus", strconv.Itoa(cores), "--pids-limit", "8192", "--log-opt", "max-size=10m", "--stop-timeout", "20"}
	if r.Memory > 0 {
		// Half is kept for it: a job without memory of its own stalls next to other work, and its tests time out.
		args = append(args, "--memory", fmt.Sprint(r.Memory, "g"), "--memory-swap", fmt.Sprint(r.Memory+1, "g"), "--memory-reservation", fmt.Sprint(r.Memory*512, "m"))
	}
	w.pick.Lock()
	defer w.pick.Unlock()
	if !r.Public { // strangers find nothing that another job left, and leave nothing
		slot, err := w.slot(ctx, r.Name)
		if err != nil {
			return err
		}
		args = append(args, "--label", "lynk.slot="+strconv.Itoa(slot))
		keep := map[string]string{"tools": "/opt/hostedtoolcache"}
		if !r.NoDocker {
			keep["docker"] = "/var/lib/docker"
			args = append(args, "--privileged", "-e", "OWN_DOCKER=1")
		}
		for what, where := range keep {
			volume := fmt.Sprintf("%s-%s-%d-%s", baseImage, r.Name, slot, what)
			if _, err := docker.Output(ctx, n, "volume", "create", "--label", "lynk.runner="+r.Name, volume); err != nil {
				return err
			}
			args = append(args, "-v", volume+":"+where)
		}
	}
	cmd := docker.Command(ctx, n, append(args, tag)...)
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.Env = append(cmd.Env, jitName+"="+o.JIT)
	if out, err := cmd.CombinedOutput(); err != nil {
		_, _ = docker.Output(ctx, n, "rm", "-fv", baseImage+"-"+o.ID)
		return fmt.Errorf("docker run: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// slot is a set of volumes that no other job uses now. Docker's store can't be shared.
func (w *worker) slot(ctx context.Context, name string) (int, error) {
	used, err := docker.Output(ctx, w.d.Node, "ps", "-a", "--filter", "label=lynk.runner="+name, "--format", `{{.Label "lynk.slot"}}`)
	if err != nil {
		return 0, err
	}
	n := 1
	for slices.Contains(strings.Fields(used), strconv.Itoa(n)) {
		n++
	}
	return n, nil
}

// image makes sure that the image is there and says its name. GitHub refuses runners that are older than a month,
// so an image older than a week is renewed, next to the jobs.
func (w *worker) image(ctx context.Context, name, dockerfile string) (string, error) {
	_, renew := ctx.Value(renewing{}).(bool)
	if !renew {
		w.build.Lock()
		defer w.build.Unlock()
	}
	base, _ := image.ReadFile("image/Dockerfile")
	start, _ := image.ReadFile("image/start.sh")
	build := func(tag, file string) error {
		label := fmt.Sprintf("%x", sha256.Sum256([]byte(file+string(base)+string(start))))
		text, err := docker.Output(ctx, w.d.Node, "image", "inspect", "--format", `{{index .Config.Labels "lynk.hash"}} {{.Created}}`, tag)
		hash, when, _ := strings.Cut(text, " ")
		if err == nil && hash == label && !renew {
			if t, err := time.Parse(time.RFC3339, when); err == nil && time.Since(t) > 7*24*time.Hour && time.Since(w.fresh[name]) > 6*time.Hour {
				w.fresh[name] = time.Now()
				go w.renew(name, dockerfile)
			}
			return nil
		}
		dir, err := os.MkdirTemp("", "lynk-runner-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		for file, text := range map[string]string{"Dockerfile": file, "start.sh": string(start)} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0600); err != nil {
				return err
			}
		}
		args := []string{"build", "--quiet", "--tag", tag, "--label", "lynk.hash=" + label, "--label", "lynk.image=" + tag}
		if renew {
			args = append(args, "--no-cache")
		}
		if tag == baseImage {
			args = append(args, "--pull")
		}
		if _, err := docker.Output(ctx, w.d.Node, append(args, dir)...); err != nil {
			return fmt.Errorf("docker build of %s: %w", tag, err)
		}
		return nil
	}
	if err := build(baseImage, string(base)); err != nil || dockerfile == "" {
		return baseImage, err
	}
	own := baseImage + ":" + strings.ToLower(name)
	return own, build(own, dockerfile)
}

type renewing struct{}

func (w *worker) renew(name, dockerfile string) {
	ctx, cancel := context.WithTimeout(context.WithValue(w.ctx, renewing{}, true), 30*time.Minute)
	defer cancel()
	if _, err := w.image(ctx, name, dockerfile); err != nil {
		w.d.Log.Warn("could not renew the image for GitHub jobs", "runner", name, "error", err)
	}
}

// sweep removes old logs, and what removed runners kept.
func (w *worker) sweep(ctx context.Context) {
	files, _ := os.ReadDir(w.d.State("runner-logs"))
	for _, f := range files {
		if i, err := f.Info(); err == nil && time.Since(i.ModTime()) > 14*24*time.Hour {
			_ = os.Remove(w.d.State("runner-logs", f.Name()))
		}
	}
	f := w.d.Settings()
	if f.Rev == "" || !w.hasDocker() {
		return
	}
	names := f.Names("runners")
	list, err := docker.Output(ctx, w.d.Node, "volume", "ls", "--filter", "label=lynk.runner", "--format", `{{.Name}} {{.Label "lynk.runner"}}`)
	if err != nil {
		return
	}
	for line := range strings.Lines(list) {
		if v := strings.Fields(line); len(v) == 2 && !slices.Contains(names, v[1]) {
			_, _ = docker.Output(ctx, w.d.Node, "volume", "rm", v[0]) // refused while a job uses it
		}
	}
	tags, _ := docker.Output(ctx, w.d.Node, "image", "ls", "--filter", "label=lynk.image", "--format", "{{.Tag}}", baseImage)
	for _, tag := range strings.Fields(tags) {
		if tag != "latest" && tag != "<none>" && !slices.ContainsFunc(names, func(n string) bool { return strings.ToLower(n) == tag }) {
			_, _ = docker.Output(ctx, w.d.Node, "image", "rm", baseImage+":"+tag)
		}
	}
}
