package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"crypto/rand"

	"github.com/actions/scaleset"
	"github.com/actions/scaleset/listener"

	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/settings"
)

// github is what we need of GitHub. Tests bring their own.
type github interface {
	// Listen calls news for every change until ctx ends or something fails. It is never called twice at the same time.
	Listen(ctx context.Context, r settings.Runner, news func(session, news) error) error
	// Leave takes the label away from GitHub.
	Leave(ctx context.Context, repo, label string) error
	// Private says whether only private repositories can send jobs: this one, or those of the organisation.
	Private(ctx context.Context, repo string) (bool, error)
}
type session interface {
	Register(ctx context.Context, name string) (jit string, err error)
	Unregister(ctx context.Context, name string) error
}
type news struct {
	Jobs     int // assigned to us and not finished
	More     int // GitHub holds them back, because we do as many as we may
	Started  []Job
	Finished []Job
}

const (
	retry    = 10 * time.Minute // leave a machine alone after a runner failed to start there
	keepJobs = 30
)

var (
	beat    = 3 * time.Second
	recheck = 30 * time.Minute // whether the repository is still private
	settle  = 2 * time.Minute  // a runner without a job this long, and no job waits: the job was cancelled
)

type started struct {
	Runner  string
	Machine string
	At      time.Time
	Memory  int64
	Job     *Job
	Done    bool      // GitHub said so
	Gone    time.Time `json:",omitzero"` // since when its machine does not see it
}

// boss is the hub's side.
type boss struct {
	d     *node.Daemon
	ctx   context.Context
	gh    github
	place func(context.Context, *node.Node, machine.Need) (machine.Choice, error)

	turn   sync.Mutex // one change of the listeners at a time
	mu     sync.Mutex
	runs   map[string]*started // by run
	states map[string]*State   // by runner
	stop   map[string]func()   // ends listening and waits for it
	asked  map[string]string   // the definition it listens with
}

func (b *boss) file() string { return b.d.State("runners.json") }

func newBoss(ctx context.Context, d *node.Daemon, gh github) *boss {
	b := &boss{d: d, ctx: ctx, gh: gh, place: machine.Place, runs: map[string]*started{}, states: map[string]*State{}, stop: map[string]func(){}, asked: map[string]string{}}
	var saved struct {
		Runs map[string]*started
		Jobs map[string][]Job
	}
	if raw, err := os.ReadFile(b.file()); err == nil && json.Unmarshal(raw, &saved) == nil {
		if saved.Runs != nil {
			b.runs = saved.Runs
		}
		for name, jobs := range saved.Jobs {
			b.states[name] = &State{Jobs: jobs}
		}
	}
	return b
}

// save and tell. The caller holds the lock.
func (b *boss) save() {
	jobs := map[string][]Job{}
	for name, s := range b.states {
		jobs[name] = s.Jobs
	}
	if err := node.WriteJSON(b.file(), map[string]any{"Runs": b.runs, "Jobs": jobs}); err != nil {
		b.d.Log.Error("runners", "error", err)
	}
}

func (b *boss) state(name string) *State {
	s := b.states[name]
	if s == nil {
		s = &State{Jobs: []Job{}}
		b.states[name] = s
	}
	return s
}

// told is what the page and the commands see: jobs under way first, then the finished ones.
func (b *boss) told() map[string]State {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]State{}
	for _, r := range b.d.Settings().Runners() {
		s := *b.state(r.Name)
		s.Jobs = slices.Clone(s.Jobs)
		for _, run := range b.runs {
			if run.Runner == r.Name && run.Job != nil && !run.Done {
				s.Jobs = append(s.Jobs, *run.Job)
			}
		}
		slices.SortFunc(s.Jobs, func(x, y Job) int { return y.Start.Compare(x.Start) })
		out[r.Name] = s
	}
	return out
}

// follow starts and ends listening as the settings say.
func (b *boss) follow() {
	b.turn.Lock()
	defer b.turn.Unlock()
	f := b.d.Settings()
	want := map[string]settings.Runner{}
	for _, r := range f.Runners() {
		if !r.Paused {
			want[r.Name] = r
		}
	}
	b.mu.Lock()
	var ending []func()
	for name, stop := range b.stop {
		if r, ok := want[name]; !ok || settings.Encode(r) != b.asked[name] {
			ending = append(ending, stop)
			delete(b.stop, name)
		}
	}
	for name := range b.states {
		if _, err := f.Runner(name); errors.Is(err, settings.ErrNone) {
			delete(b.states, name)
		}
	}
	b.mu.Unlock()
	var all sync.WaitGroup
	for _, stop := range ending {
		all.Go(stop)
	}
	all.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	for name, r := range want {
		if b.stop[name] == nil {
			c, cancel := context.WithCancel(b.ctx)
			done := make(chan struct{})
			go func() { defer close(done); b.keep(c, r) }()
			b.stop[name], b.asked[name] = func() { cancel(); <-done }, settings.Encode(r)
		}
	}
}

// keep listens for one runner, again and again.
func (b *boss) keep(ctx context.Context, r settings.Runner) {
	key := "runner/" + r.Name
	wait, bad := 10*time.Second, time.Time{}
	for ctx.Err() == nil {
		begin := time.Now()
		err := b.listen(ctx, r, func() {
			bad = time.Time{}
			_ = notify.Solved(ctx, b.d.Node, key)
		})
		if ctx.Err() != nil {
			break
		}
		if time.Since(begin) > time.Minute {
			wait = 10 * time.Second
		}
		text := "GitHub ended the connection"
		if err != nil {
			text = err.Error()
		}
		b.mu.Lock()
		s := b.state(r.Name)
		s.Listening, s.Problem = false, text
		b.mu.Unlock()
		if bad.IsZero() {
			bad = time.Now()
		}
		if time.Since(bad) > 15*time.Minute {
			_ = notify.Report(ctx, b.d.Node, notify.Trouble{Key: key, Title: "The runner " + r.Name + " takes no jobs", Show: "lynk runner show " + r.Name, Log: text, Do: "tell"})
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		wait = min(2*wait, 5*time.Minute)
	}
	b.mu.Lock()
	s := b.state(r.Name)
	s.Listening, s.Waiting, s.Why, s.Problem = false, 0, "", ""
	b.mu.Unlock()
}

func (b *boss) listen(ctx context.Context, r settings.Runner, good func()) error {
	ctx, cancel := context.WithCancelCause(ctx)
	var work sync.WaitGroup
	defer work.Wait()
	defer cancel(nil)
	check := func() error {
		if r.Public {
			return nil
		}
		private, err := b.gh.Private(ctx, r.Repo)
		if err == nil && !private {
			err = notPrivate{r}
		}
		return err
	}
	if err := check(); err != nil {
		return err
	}
	var mu sync.Mutex
	var at session
	jobs, more := 0, 0
	poke := make(chan struct{}, 1)
	work.Go(func() { // starting takes a while and may have to wait for room, so not in the way of the news
		checked := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-poke:
			case <-time.After(beat):
			}
			mu.Lock()
			s, n, m := at, jobs, more
			mu.Unlock()
			if s != nil {
				b.match(ctx, r, s, n, m)
			}
			if time.Since(checked) > recheck {
				checked = time.Now()
				var public notPrivate
				if err := check(); errors.As(err, &public) {
					cancel(err)
				}
			}
		}
	})
	err := b.gh.Listen(ctx, r, func(s session, n news) error {
		mu.Lock()
		at, jobs, more = s, n.Jobs, n.More
		mu.Unlock()
		b.heard(r, n)
		good()
		select {
		case poke <- struct{}{}:
		default:
		}
		return nil
	})
	if why := context.Cause(ctx); why != nil && !errors.Is(why, context.Canceled) {
		return why
	}
	return err
}

// notPrivate: anyone can propose a change there, and with it run a program here.
type notPrivate struct{ settings.Runner }

func (e notPrivate) Unwrap() error {
	return node.Fix("runner_public", e.Error(), "lynk runner set "+e.Name+" --public yes", true)
}
func (e notPrivate) Error() string {
	what := e.Repo + " is public"
	if !strings.Contains(e.Repo, "/") {
		what = e.Repo + " lets its public repositories use runners (its Settings, Actions, Runner groups, Default)"
	}
	if e.System == "mac" {
		return what + ". A job on a Mac runs as you, with your files and keys, so that is for private repositories only"
	}
	return fmt.Sprintf("%s: anyone who proposes a change there could run programs on your machines. First set Settings, Actions, General, \"Require approval for all external contributors\" on GitHub, then: lynk runner set %s --public yes", what, e.Name)
}

// heard writes down which jobs began and ended.
func (b *boss) heard(r settings.Runner, n news) {
	b.mu.Lock()
	s := b.state(r.Name)
	s.Listening, s.Problem = true, ""
	for _, j := range n.Started {
		run := b.runs[j.Run]
		if run == nil {
			run = &started{Runner: r.Name, At: time.Now()}
			b.runs[j.Run] = run
		}
		j.Machine = run.Machine
		run.Job = &j
	}
	for _, j := range n.Finished {
		if run := b.runs[j.Run]; run != nil {
			run.Done = true
			j.Machine = run.Machine
			if run.Job != nil && j.Start.IsZero() {
				j.Start = run.Job.Start
			}
		}
		s.finish(j)
	}
	if len(n.Started)+len(n.Finished) > 0 {
		b.save()
	}
	b.mu.Unlock()
	if len(n.Started) > 0 {
		_ = notify.Solved(b.ctx, b.d.Node, "runner/"+r.Name)
	}
}

// finish adds a job to the list. GitHub may say it twice.
func (s *State) finish(j Job) {
	s.Jobs = slices.DeleteFunc(s.Jobs, func(old Job) bool { return old.Run == j.Run && old.Link == j.Link && old.Name == j.Name })
	s.Jobs = slices.Insert(s.Jobs, 0, j)
	s.Jobs = s.Jobs[:min(len(s.Jobs), keepJobs)]
}

// match brings the number of runners in line with the number of jobs.
func (b *boss) match(ctx context.Context, r settings.Runner, s session, jobs, more int) {
	live, taken := b.count(r)
	unfit := unfit(r, b.d.Looks())
	if len(live) > jobs {
		b.idle(ctx, r, s, live, len(live)-jobs)
	}
	why := ""
	for n := len(live); n < min(jobs, r.Most); n++ {
		if err := b.start(ctx, r, s, taken, unfit); err != nil {
			why = err.Error()
			break
		}
	}
	if ctx.Err() != nil {
		return
	}
	live, _ = b.count(r)
	b.mu.Lock()
	defer b.mu.Unlock()
	state := b.state(r.Name)
	state.Waiting, state.Why = max(0, jobs-len(live))+more, why
	if state.Waiting > 0 && why == "" {
		state.Why = fmt.Sprintf("%d at once is the limit", r.Most)
	}
}

// prune forgets runners that ended.
func (b *boss) prune() {
	looks, names := b.d.Looks(), b.d.Settings().Names("runners")
	seen := map[string]Run{}
	for _, l := range looks {
		var told Told
		l.Part("runners", &told)
		for _, run := range told.Runs {
			seen[run.ID] = run
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	changed := false
	for id, run := range b.runs {
		there, ok := seen[id]
		look, known := looks[run.Machine]
		switch {
		case ok && there.State != "failed":
			run.Gone = time.Time{}
			continue
		case !slices.Contains(names, run.Runner):
			delete(b.runs, id)
			changed = true
			continue
		case ok || run.Done && time.Since(run.At) > time.Minute:
		case run.Gone.IsZero():
			// Its machine has not said yet that it started, or is away for a moment.
			if time.Since(run.At) > 20*time.Second && (!known || !look.Away || time.Since(look.At) > 30*time.Minute) {
				run.Gone = time.Now()
			}
			continue
		case time.Since(run.Gone) < time.Minute: // GitHub says how a job ended a moment later
			continue
		}
		if run.Job != nil && !run.Done {
			j := *run.Job
			j.End, j.Result = time.Now(), "unknown"
			if !run.Gone.IsZero() {
				j.End = run.Gone
			}
			b.state(run.Runner).finish(j)
		}
		delete(b.runs, id)
		changed = true
	}
	if changed {
		b.save()
	}
}

// unfit says which machines can't take the jobs of r.
func unfit(r settings.Runner, looks map[string]node.Look) map[string]string {
	out := map[string]string{}
	for name, l := range looks {
		var facts machine.Facts
		if !l.Part("machine", &facts) {
			continue
		}
		switch {
		case len(r.On) > 0 && !slices.Contains(r.On, name):
			out[name] = "not chosen for this runner"
		case r.System == "mac" && facts.OS != "darwin":
			out[name] = "not a Mac"
		case r.System != "mac" && !facts.Tools["docker"].OK:
			out[name] = "needs Docker"
		case r.Arch != "" && archOf(facts.Arch) != r.Arch:
			out[name] = "not " + r.Arch
		}
		var told Told
		l.Part("runners", &told)
		for _, run := range told.Runs {
			if run.State == "failed" && run.Runner == r.Name && out[name] == "" {
				out[name] = run.Problem
			}
		}
	}
	return out
}

func need(r settings.Runner, unfit map[string]string, taken map[string]int64) machine.Need {
	return machine.Need{Group: "runners", Memory: gigabytes(r.Memory), Disk: gigabytes(10), Free: 1, Taken: taken, Unfit: unfit}
}

// count finds the runners of r that live, and the memory that machines promised lately.
func (b *boss) count(r settings.Runner) (live []string, taken map[string]int64) {
	taken = map[string]int64{}
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, run := range b.runs {
		if run.Done || !run.Gone.IsZero() && run.Job == nil && time.Since(run.Gone) > 10*time.Second {
			continue
		}
		if time.Since(run.At) < 3*time.Minute {
			taken[run.Machine] += run.Memory
		}
		if run.Runner == r.Name {
			live = append(live, id)
		}
	}
	return live, taken
}

func archOf(s string) string {
	switch s {
	case "x86_64":
		return "amd64"
	case "aarch64":
		return "arm64"
	}
	return s
}

func (b *boss) start(ctx context.Context, r settings.Runner, s session, taken map[string]int64, unfit map[string]string) error {
	choice, err := b.place(ctx, b.d.Node, need(r, unfit, taken))
	if err != nil {
		return err
	}
	id := strings.ToLower(r.Name + "-" + rand.Text()[:10])
	jit, err := s.Register(ctx, id)
	if err != nil {
		return fmt.Errorf("GitHub refused a new runner: %w", err)
	}
	b.mu.Lock()
	b.runs[id] = &started{Runner: r.Name, Machine: choice.Machine, At: time.Now(), Memory: gigabytes(r.Memory)}
	b.save()
	b.mu.Unlock()
	f := b.d.Settings()
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	err = b.d.JSON(c, choice.Machine, "POST", "/runner/start", order{ID: id, JIT: jit, Runner: r, Dockerfile: f.Data["runners/"+r.Name+".Dockerfile"]}, nil)
	if err != nil {
		b.mu.Lock()
		delete(b.runs, id)
		b.save()
		b.mu.Unlock()
		unfit[choice.Machine] = err.Error()
		_ = s.Unregister(context.WithoutCancel(ctx), id)
		return fmt.Errorf("%s could not start a runner: %w", choice.Machine, err)
	}
	taken[choice.Machine] += gigabytes(r.Memory)
	return nil
}

// idle ends runners whose job was cancelled before it began. One that works is never touched.
func (b *boss) idle(ctx context.Context, r settings.Runner, s session, live []string, extra int) {
	running := map[string]bool{}
	for _, l := range b.d.Looks() {
		var told Told
		l.Part("runners", &told)
		for _, run := range told.Runs {
			running[run.ID] = run.State == "running" && time.Since(run.Since) > settle
		}
	}
	for _, id := range live {
		b.mu.Lock()
		run := b.runs[id]
		ok := run != nil && run.Job == nil && running[id]
		var where string
		if ok {
			where = run.Machine
		}
		b.mu.Unlock()
		if !ok || extra == 0 {
			continue
		}
		extra--
		// GitHub refuses this while it works on a job, so the two can't cross.
		if s.Unregister(ctx, id) == nil {
			_ = b.d.JSON(ctx, where, "POST", "/runner/stop", order{ID: id}, nil)
		}
	}
}

// leave takes a label from GitHub once nobody here uses it.
func (b *boss) leave(ctx context.Context, r settings.Runner) error {
	b.follow()
	for _, now := range b.d.Settings().Runners() {
		if strings.EqualFold(now.Repo, r.Repo) && strings.EqualFold(now.Label, r.Label) {
			return nil
		}
	}
	return b.gh.Leave(ctx, r.Repo, r.Label)
}

// ---- GitHub itself --------------------------------------------------------------

type actions struct{ n *node.Node }

func (a actions) gh(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Env = a.n.Env()
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		err = errors.New(strings.TrimSpace(notify.Redact(string(exit.Stderr))))
	}
	return strings.TrimSpace(string(out)), err
}

func (a actions) Private(ctx context.Context, repo string) (bool, error) {
	what, ask := "repos/"+repo, ".private"
	if !strings.Contains(repo, "/") {
		what, ask = fmt.Sprintf("orgs/%s/actions/runner-groups/%d", repo, group), ".allows_public_repositories | not"
	}
	out, err := a.gh(ctx, "api", what, "--jq", ask)
	if err != nil {
		return false, fmt.Errorf("%s could not look at %s: %w", a.n.Name, repo, err)
	}
	return out == "true", nil
}

func (a actions) client(ctx context.Context, repo string) (*scaleset.Client, error) {
	token, err := a.gh(ctx, "auth", "token", "--hostname", "github.com")
	if err != nil || token == "" {
		return nil, fmt.Errorf("sign in to GitHub on %s: gh auth login", a.n.Name)
	}
	return scaleset.NewClientWithPersonalAccessToken(scaleset.NewClientWithPersonalAccessTokenConfig{
		GitHubConfigURL: "https://github.com/" + repo, PersonalAccessToken: token, SystemInfo: scaleset.SystemInfo{System: "lynk", Version: node.Version},
	}, scaleset.WithLogger(slog.New(slog.DiscardHandler)))
}

const group = 1 // GitHub's default group of runners

func (a actions) explain(err error, repo string) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	text := notify.Redact(err.Error())
	switch {
	case errors.Is(err, scaleset.ConflictError), strings.Contains(text, "409"):
		return errors.New("another program still listens for this label, or the last connection has not ended yet. LYNK tries again by itself")
	case errors.Is(err, scaleset.UnauthorizedError), errors.Is(err, scaleset.NotFoundError), strings.Contains(text, "403"), strings.Contains(text, "404"), strings.Contains(text, "401"):
		if strings.Contains(repo, "/") {
			return fmt.Errorf("GitHub does not let %s manage runners of %s. You must be an admin there. Check gh auth status on %s, then: gh auth refresh -s repo", a.n.Name, repo, a.n.Name)
		}
		return fmt.Errorf("GitHub does not let %s manage runners of %s. You must own it. On %s: gh auth refresh -s admin:org", a.n.Name, repo, a.n.Name)
	}
	return errors.New(text)
}

func (a actions) Leave(ctx context.Context, repo, label string) error {
	c, err := a.client(ctx, repo)
	if err != nil {
		return err
	}
	set, err := c.GetRunnerScaleSet(ctx, group, label)
	if err == nil && set != nil {
		err = c.DeleteRunnerScaleSet(ctx, set.ID)
	}
	return a.explain(err, repo)
}

func (a actions) Listen(ctx context.Context, r settings.Runner, tell func(session, news) error) error {
	c, err := a.client(ctx, r.Repo)
	if err != nil {
		return err
	}
	set, err := c.GetRunnerScaleSet(ctx, group, r.Label)
	if err == nil && set == nil {
		set, err = c.CreateRunnerScaleSet(ctx, &scaleset.RunnerScaleSet{Name: r.Label, RunnerGroupID: group, Labels: []scaleset.Label{{Type: "System", Name: r.Label}}, RunnerSetting: scaleset.RunnerSetting{DisableUpdate: true}})
	}
	if err != nil {
		return a.explain(err, r.Repo)
	}
	c.SetSystemInfo(scaleset.SystemInfo{System: "lynk", Version: node.Version, ScaleSetID: set.ID})
	messages, err := c.MessageSessionClient(ctx, set.ID, a.n.Name)
	if err != nil {
		return a.explain(err, r.Repo)
	}
	defer func() {
		last, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
		defer cancel()
		_ = messages.Close(last)
	}()
	l, err := listener.New(messages, listener.Config{ScaleSetID: set.ID, MaxRunners: r.Most})
	if err != nil {
		return err
	}
	return a.explain(l.Run(ctx, &line{c: c, set: set.ID, messages: messages, tell: tell}), r.Repo)
}

// line turns what GitHub says into news.
type line struct {
	c        *scaleset.Client
	set      int
	messages *scaleset.MessageSessionClient
	tell     func(session, news) error
	jobs     int
	more     int
}

func (l *line) Scale(ctx context.Context, m *scaleset.RunnerScaleSetMessage) error {
	n := news{}
	if m != nil {
		var ids []int64
		for _, j := range m.JobAvailableMessages {
			ids = append(ids, j.RunnerRequestID)
		}
		if len(ids) > 0 {
			if _, err := l.messages.AcquireJobs(ctx, ids); err != nil {
				return err
			}
		}
		for _, j := range m.JobStartedMessages {
			n.Started = append(n.Started, jobOf(j.JobMessageBase, j.RunnerName, ""))
		}
		for _, j := range m.JobCompletedMessages {
			n.Finished = append(n.Finished, jobOf(j.JobMessageBase, j.RunnerName, strings.ToLower(j.Result)))
		}
		if m.Statistics != nil {
			l.jobs, l.more = m.Statistics.TotalAssignedJobs, m.Statistics.TotalAvailableJobs
		}
	}
	n.Jobs, n.More = l.jobs, l.more
	return l.tell(l, n)
}

func (l *line) Register(ctx context.Context, name string) (string, error) {
	jit, err := l.c.GenerateJitRunnerConfig(ctx, &scaleset.RunnerScaleSetJitRunnerSetting{Name: name, WorkFolder: "_work"}, l.set)
	if err != nil {
		return "", errors.New(notify.Redact(err.Error()))
	}
	return jit.EncodedJITConfig, nil
}

func (l *line) Unregister(ctx context.Context, name string) error {
	r, err := l.c.GetRunnerByName(ctx, name)
	if err != nil || r == nil {
		return err
	}
	return l.c.RemoveRunner(ctx, int64(r.ID))
}

func jobOf(j scaleset.JobMessageBase, run, result string) Job {
	repo := j.OwnerName + "/" + j.RepositoryName
	file, _, _ := strings.Cut(j.JobWorkflowRef, "@")
	out := Job{Run: run, Repo: repo, Name: j.JobDisplayName, Workflow: strings.TrimSuffix(strings.TrimSuffix(path.Base(file), ".yml"), ".yaml"),
		Link: fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, j.WorkflowRunID), Queued: j.QueueTime, Start: j.RunnerAssignTime, Result: result}
	if result != "" {
		if out.End = j.FinishTime; out.End.IsZero() {
			out.End = time.Now()
		}
	} else if out.Start.IsZero() {
		out.Start = time.Now()
	}
	return out
}

// Start is the module's daemon part, on every machine.
func Start(d *node.Daemon) { start(d, actions{d.Node}) }

func start(d *node.Daemon, gh github) *worker {
	ctx, end := context.WithCancel(context.Background())
	w := newWorker(ctx, d)
	d.Mux.HandleFunc("POST /runner/start", w.serve(w.start))
	d.Mux.HandleFunc("POST /runner/stop", w.serve(w.stop))
	wake := make(chan struct{}, 1)
	d.OnChange(func(_, f settings.Files) {
		w.forget(f)
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	var b *boss
	if d.IsHub() {
		b = newBoss(ctx, d, gh)
		d.Mux.HandleFunc("POST /runner/leave", func(rw http.ResponseWriter, r *http.Request) {
			var def settings.Runner
			if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&def) != nil || !repoName.MatchString(def.Repo) || !labelName.MatchString(def.Label) {
				http.Error(rw, "invalid runner", 400)
				return
			}
			if err := b.leave(r.Context(), def); err != nil {
				http.Error(rw, err.Error(), 502)
				return
			}
			node.Reply(rw, true)
		})
	}
	d.Go(func(ctx context.Context) {
		defer end()
		for ctx.Err() == nil {
			told := Told{Runs: w.look(ctx)}
			if b != nil {
				b.prune()
				b.follow()
				told.States = b.told()
			}
			_ = d.Tell("runners", told)
			select {
			case <-ctx.Done():
			case <-wake:
			case <-w.news:
			case <-time.After(beat):
			}
		}
		if b != nil {
			b.close()
		}
	})
	return w
}

// close ends all sessions, so that the next daemon can begin at once.
func (b *boss) close() {
	b.turn.Lock()
	defer b.turn.Unlock()
	b.mu.Lock()
	stops := b.stop
	b.stop = map[string]func(){}
	b.mu.Unlock()
	var all sync.WaitGroup
	for _, stop := range stops {
		all.Go(stop)
	}
	all.Wait()
}
