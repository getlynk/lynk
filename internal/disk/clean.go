package disk

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/settings"
)

var postCleanWait = 30 * time.Second
var postCleanStep = 2 * time.Second
var space = machine.Space

func lock(n *node.Node) (*os.File, error) {
	if e := os.MkdirAll(n.State("disk"), 0700); e != nil {
		return nil, e
	}
	f, e := os.OpenFile(n.State("disk", "lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return nil, e
	}
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		f.Close()
		if errors.Is(e, syscall.EWOULDBLOCK) {
			return nil, &node.Problem{Code: "disk_busy", Text: "Disk cleanup is already running"}
		}
		return nil, e
	}
	return f, nil
}

type planner struct {
	ctx  context.Context
	n    *node.Node
	m    settings.Machine
	o    Options
	p    Plan
	a    activity
	now  time.Time
	ms   []mount
	seen counter
}

func (b *planner) warn(s string) {
	if !slices.Contains(b.p.Warnings, s) {
		b.p.Warnings = append(b.p.Warnings, s)
	}
}
func (b *planner) wants(target, tier string) bool {
	if len(b.o.Only) > 0 && !slices.Contains(b.o.Only, target) {
		return false
	}
	if b.o.TmpOnly && !strings.HasPrefix(target, "tmp-") {
		return false
	}
	return tier == "safe" || tier == "ask" && b.o.DryRun || tier == "moderate" && b.o.Tier == "moderate"
}
func (b *planner) offer(i Item, do func(context.Context) error) {
	i.remove = nil
	if !b.wants(i.Target, i.Tier) || slices.Contains(b.m.Keep, i.Target) || i.Path != "" && KeptPath(b.n.Home, i.Path, b.m.Keep) {
		return
	}
	if i.Tier != "ask" {
		i.remove = do
	}
	b.p.Items = append(b.p.Items, i)
}
func (b *planner) hours(r, t, e int) time.Duration {
	return time.Duration(pressure(b.p.Level, r, t, e)) * time.Hour
}
func (b *planner) warm() time.Duration { return time.Duration(warmDays(config(b.m), b.p.Level)) * day }
func tmp(n *node.Node) string {
	if h, _ := os.UserHomeDir(); h == n.Home {
		return node.Real(os.TempDir())
	}
	return filepath.Join(n.Home, "tmp")
}
func sameDevice(a, b string) bool {
	x, e := os.Stat(a)
	if e != nil {
		return false
	}
	y, e := os.Stat(b)
	return e == nil && key(x).dev == key(y).dev
}
func isRealHome(n *node.Node) bool {
	realHome, e := os.UserHomeDir()
	return e == nil && realHome != "" && node.Real(realHome) == node.Real(n.Home)
}
func (b *planner) allowed(p string) bool {
	if runtime.GOOS == "darwin" && darwinProtected(b.n.Home, p) {
		return false
	}
	mt := mountFor(b.ms, p)
	if !mt.local() || !filepath.IsAbs(p) || p == mt.path || KeptPath(b.n.Home, p, b.m.Keep) {
		return false
	}
	for _, m := range b.ms {
		if within(m.path, p) {
			return false
		}
	}
	if b.o.TmpOnly {
		return mt.kind == "tmpfs" && mt.path == "/tmp" && sameDevice(p, "/tmp")
	}
	return sameDevice(p, b.n.Home)
}

var planNow = time.Now

func BuildPlan(ctx context.Context, n *node.Node, o Options) (Plan, error) {
	if !o.DryRun {
		f, e := lock(n)
		if e != nil {
			return Plan{}, e
		}
		defer node.Unlock(f)
	}
	m := n.Me()
	cfg := config(m)
	b := planner{ctx: ctx, n: n, m: m, o: o, now: planNow(), ms: mounts(), seen: counter{}}
	if slices.Contains(m.Keep, "all") || o.Auto && cfg.Auto == "off" {
		b.warn("Cleaning is off")
		return b.p, nil
	}
	if frozen(cfg.Freeze, b.now) {
		b.warn("Cleanup is paused by a freeze window")
		return b.p, nil
	}
	path, kind := n.Home, "home"
	if !o.TmpOnly && len(o.Only) > 0 && mountFor(b.ms, "/tmp").kind == "tmpfs" && !slices.ContainsFunc(o.Only, func(s string) bool { return !strings.HasPrefix(s, "tmp-") }) {
		o.TmpOnly = true
		b.o.TmpOnly = true
	}
	if o.TmpOnly {
		if !isRealHome(n) {
			return b.p, nil
		}
		path, kind = "/tmp", "tmpfs"
		if mountFor(b.ms, path).kind != "tmpfs" {
			return Plan{}, errors.New("no temporary disk")
		}
	}
	total, free := space(path)
	pol := Policy(m, total, free, kind)
	b.p.Level = pol.Level
	b.p.TmpOnly = o.TmpOnly
	if o.Level != "" {
		b.p.Level = o.Level
	}
	if o.Auto {
		b.o.Tier = "safe"
		if pol.Moderate {
			b.o.Tier = "moderate"
		}
		if restartGuard(ctx, n) {
			b.warn("A free-space check may start services. Unattended cleanup skipped")
			return b.p, nil
		}
	}
	b.a = inspectUse(ctx, n, true)
	if b.a.Unknown {
		b.warn("Could not check running processes. Kept folders")
	}
	if b.a.DockerUnreachable {
		b.warn("Could not check Docker mounts. Kept worktrees and project folders")
	}
	if !b.a.Unknown {
		b.temporary()
	}
	if !o.TmpOnly {
		if !b.a.Unknown {
			if !b.a.DockerUnreachable {
				b.repositories()
			}
			b.caches()
			if Idle != nil && !b.a.DockerUnreachable && (b.wants("servers", "safe") || b.wants("databases", "safe")) {
				if e := Idle(ctx, n, func(kind, root, label string, do func() error) {
					if !KeptPath(n.Home, root, m.Keep) && !slices.Contains(m.Keep, kind) && (root == "" || sameDevice(n.Home, root)) {
						b.offer(Item{Target: kind, Tier: "safe", Path: root, Why: notify.Redact(label)}, func(context.Context) error { return do() })
					}
				}); e != nil {
					b.warn("Could not check idle servers and databases")
				}
			}
		}
		if isRealHome(n) {
			b.docker()
		}
		if o.DryRun && !b.a.Unknown {
			b.ask()
		}
		for _, provider := range providers {
			if b.a.Unknown {
				break
			}
			if e := provider(ctx, n, b.o, b.offer); e != nil {
				b.warn(notify.Redact(e.Error()))
			}
		}
	}
	return b.p, ctx.Err()
}
func restartGuard(ctx context.Context, n *node.Node) bool {
	risk := false
	hasRestart := func(s string) bool {
		var active strings.Builder
		for line := range strings.Lines(s) {
			t := strings.TrimSpace(line)
			if t == "" || strings.HasPrefix(t, "#") {
				continue
			}
			active.WriteString(t)
			active.WriteByte('\n')
		}
		body := active.String()
		if !strings.Contains(body, "df ") && !strings.Contains(body, "statfs") {
			return false
		}
		for _, pat := range []string{"systemctl ", "docker start", "docker restart", "docker compose up", "docker compose restart", "launchctl load", "launchctl kickstart", "service "} {
			if strings.Contains(body, pat) {
				return true
			}
		}
		return false
	}
	visit := func(s string) {
		if hasRestart(s) {
			risk = true
		}
		for line := range strings.Lines(s) {
			t := strings.TrimSpace(line)
			if t == "" || strings.HasPrefix(t, "#") {
				continue
			}
			for _, word := range strings.Fields(t) {
				p := strings.Trim(strings.TrimPrefix(word, "ExecStart="), "\"'")
				if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "$HOME/") || strings.HasPrefix(p, "%h/") {
					p = filepath.Join(n.Home, strings.SplitN(p, "/", 2)[1])
				}
				if filepath.IsAbs(p) && (strings.HasSuffix(p, ".sh") || within(p, n.Home)) {
					if runtime.GOOS == "darwin" && darwinProtected(n.Home, p) {
						continue
					}
					if st, e := os.Lstat(p); e == nil && st.Mode().IsRegular() && st.Size() < 1e6 {
						data, _ := os.ReadFile(p)
						if hasRestart(string(data)) {
							risk = true
						}
					}
				}
			}
		}
	}
	cron, _ := probe(ctx, "crontab", "-l")
	visit(cron)
	for _, dir := range []string{filepath.Join(n.Home, ".config/systemd/user"), filepath.Join(n.Home, "Library/LaunchAgents")} {
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, e error) error {
			if e == nil && d.Type().IsRegular() {
				if data, e := os.ReadFile(p); e == nil {
					visit(string(data))
				}
			}
			return nil
		})
	}
	return risk
}

var changed = errors.New("kept because the target changed or is in use")

func checkTree(ctx context.Context, p string, cut time.Time, seen counter) (Category, bool) {
	st, e := os.Lstat(p)
	var c Category
	real, err := filepath.EvalSymlinks(p)
	if e != nil || err != nil || real != p || !isOwnUID(st) || !(st.IsDir() || st.Mode().IsRegular()) {
		return c, false
	}
	dev := key(st).dev
	e = filepath.WalkDir(p, func(path string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s, e := d.Info()
		if e != nil || !isOwnUID(s) || key(s).dev != dev || !s.ModTime().Before(cut) || !statCtime(s).Before(cut) {
			return changed
		}
		if seen != nil {
			seen.add(&c, s)
		}
		return nil
	})
	return c, e == nil
}
func removePath(p string, want os.FileInfo) error {
	real, e := filepath.EvalSymlinks(p)
	if e != nil || real != p {
		return changed
	}
	parent, e := os.OpenRoot(filepath.Dir(p))
	if e != nil {
		return e
	}
	defer parent.Close()
	base := filepath.Base(p)
	st, e := parent.Lstat(base)
	if e != nil || !os.SameFile(st, want) || !isOwnUID(st) || st.Mode()&os.ModeSymlink != 0 {
		return changed
	}
	return parent.RemoveAll(base)
}

type gate func(context.Context, activity) bool

func (b *planner) file(target, tier, p string, age time.Duration, tools string, guard gate, do func(context.Context) error) bool {
	if slices.Contains(b.m.Keep, target) || !b.wants(target, tier) || !b.allowed(p) || b.a.busy(b.n.Home, p) || b.a.running(tools) {
		return false
	}
	st, e := os.Lstat(p)
	if e != nil || !st.IsDir() && target != "server-logs" {
		return false
	}
	cut := b.now.Add(-age)
	if !ModAndChangeOld(p, cut) || guard != nil && !guard(b.ctx, b.a) {
		return false
	}
	c, ok := checkTree(b.ctx, p, cut, b.seen)
	if !ok || target == "tmp-caches" && c.Bytes < 10e6 {
		return false
	}
	i := Item{Target: target, Tier: tier, Path: p, Why: fmt.Sprintf("Unused for at least %d hours", int(age.Hours())), Counted: c.Bytes, UpTo: c.UpTo, AtLeast: c.AtLeast}
	b.offer(i, func(ctx context.Context) error {
		b.ms = mounts()
		a := inspectUse(ctx, b.n, true)
		if a.busy(b.n.Home, p) || a.running(tools) || a.DockerUnreachable && (strings.HasPrefix(target, "worktree") || target == "project-deps" || target == "native-builds") || !b.allowed(p) || guard != nil && !guard(ctx, a) {
			return changed
		}
		if _, ok := checkTree(ctx, p, cut, nil); !ok || ctx.Err() != nil {
			return changed
		}
		current, e := os.Lstat(p)
		if e != nil || !os.SameFile(st, current) {
			return changed
		}
		if do != nil {
			return do(ctx)
		}
		return removePath(p, st)
	})
	return true
}
func ensureReserve(n *node.Node) {
	p := n.State("disk", "audit.reserve")
	if _, e := os.Stat(p); e == nil {
		return
	}
	_ = os.WriteFile(p, make([]byte, 64*1024), 0600)
}
func writeAudit(p string, row map[string]any) error {
	f, e := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	if e = f.Chmod(0600); e != nil {
		return e
	}
	row["at"] = time.Now()
	if e = json.NewEncoder(f).Encode(row); e != nil {
		return e
	}
	return f.Sync()
}
func audit(n *node.Node, row map[string]any) error {
	p := n.State("disk", "deletions.jsonl")
	if st, e := os.Lstat(p); e == nil && st.Size() >= 10e6 {
		for i := 5; i > 0; i-- {
			src := p
			if i > 1 {
				src += fmt.Sprintf(".%d", i-1)
			}
			if e := os.Rename(src, fmt.Sprintf("%s.%d", p, i)); e != nil && !os.IsNotExist(e) {
				return e
			}
		}
	}
	err := writeAudit(p, row)
	if errors.Is(err, syscall.ENOSPC) {
		if rmErr := os.Remove(n.State("disk", "audit.reserve")); rmErr == nil {
			err = writeAudit(p, row)
		}
	}
	if err == nil {
		ensureReserve(n)
	}
	return err
}
func settle(ctx context.Context, path string, before, want int64) int64 {
	end := time.Now().Add(postCleanWait)
	for {
		_, after := space(path)
		if after-before >= want || want <= 0 || !time.Now().Before(end) {
			return after
		}
		select {
		case <-ctx.Done():
			return after
		case <-time.After(min(postCleanStep, time.Until(end))):
		}
	}
}
func RunPlan(ctx context.Context, n *node.Node, p Plan, o Options) (Result, error) {
	r := Result{Warnings: slices.Clone(p.Warnings)}
	f, e := lock(n)
	if e != nil {
		return r, e
	}
	defer node.Unlock(f)
	path, kind := n.Home, "home"
	if p.TmpOnly {
		if mt := mountFor(mounts(), "/tmp"); mt.kind != "tmpfs" || mt.path != "/tmp" {
			return r, changed
		}
		path, kind = "/tmp", "tmpfs"
	}
	total, free := space(path)
	r.FreeBefore = free
	r.FreeAfter = free
	m := n.Me()
	pol := Policy(m, total, free, kind)
	if o.DryRun || !o.Auto && o.Tier == "moderate" && !o.Yes {
		return r, nil
	}
	if o.Auto && config(m).Auto == "off" || slices.Contains(m.Keep, "all") {
		return r, nil
	}
	var targets []string
	groups := map[string][]Item{}
	for _, i := range p.Items {
		if i.remove == nil || i.Tier == "ask" || slices.Contains(m.Keep, i.Target) || i.Path != "" && KeptPath(n.Home, i.Path, m.Keep) || len(o.Only) > 0 && !slices.Contains(o.Only, i.Target) {
			continue
		}
		if i.Target == "docker-images" && !m.AllImages || strings.HasPrefix(i.Target, "docker-") && slices.Contains(m.Keep, "docker") || (i.Target == "docker-images" || i.Target == "docker-dangling") && slices.Contains(m.Keep, "images") {
			continue
		}
		if i.Tier != "safe" && !(i.Tier == "moderate" && (o.Auto && pol.Moderate || !o.Auto && o.Yes && o.Tier == "moderate")) {
			continue
		}
		if p.TmpOnly && (!strings.HasPrefix(i.Target, "tmp-") || !within(i.Path, "/tmp") || !sameDevice(path, i.Path)) {
			continue
		}
		if len(groups[i.Target]) == 0 {
			targets = append(targets, i.Target)
		}
		groups[i.Target] = append(groups[i.Target], i)
	}
	if len(targets) > 0 {
		_ = record(n, time.Now(), inventory(n, mounts()), "before")
	}
	poor := 0
	for _, target := range targets {
		_, before := space(path)
		var want int64
		for _, i := range groups[target] {
			if ctx.Err() != nil {
				return r, ctx.Err()
			}
			if frozen(config(n.Me()).Freeze, time.Now()) {
				return r, errors.New("cleanup paused by freeze window")
			}
			id := rand.Text()
			_, prev := space(path)
			if e := audit(n, map[string]any{"id": id, "step": "start", "target": target, "path": notify.Redact(i.Path), "tier": i.Tier, "why": notify.Redact(i.Why), "counted": i.Counted, "at_least": i.AtLeast, "free_before": prev}); e != nil {
				return r, e
			}
			err := i.remove(ctx)
			msg := ""
			if err != nil {
				msg = notify.Redact(err.Error())
				r.Warnings = append(r.Warnings, target+": "+msg)
			} else {
				r.Done++
				want += i.AtLeast
			}
			_, after := space(path)
			if e := audit(n, map[string]any{"id": id, "step": "done", "free_after": after, "error": msg}); e != nil {
				return r, e
			}
		}
		after := settle(ctx, path, before, want)
		if want > 500e6 && after-before < want/10 {
			poor++
		} else {
			poor = 0
		}
		if poor >= 2 {
			r.Warnings = append(r.Warnings, "Stopped after two categories freed less than 10% of the estimate")
			break
		}
	}
	if len(targets) > 0 {
		_ = record(n, time.Now(), inventory(n, mounts()), "after")
	}
	total, r.FreeAfter = space(path)
	if Policy(m, total, r.FreeAfter, kind).Level == "emergency" {
		r.Warnings = append(r.Warnings, "Disk space is still below the floor")
	}
	return r, ctx.Err()
}
