package machine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/t3"
	"github.com/getlynk/lynk/internal/telemetry"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

func clean(c *cli.Ctx) error {
	var done []string
	e := cleanup(c, c.Node, c.Has("--dry-run"), func(format string, a ...any) { s := fmt.Sprintf(format, a...); done = append(done, s); c.Say("%s", s) })
	c.Set("actions", done)
	if e != nil {
		c.Attention()
		c.Say("%s", e)
	}
	if !c.Has("--dry-run") {
		telemetry.Count(c.Node, "clean", nil)
	}
	return nil
}
func used(ctx context.Context, n *node.Node) string {
	var b strings.Builder
	ps, ok := probe(ctx, "ps", "-axww", "-o", "args=")
	if !ok {
		return ""
	}
	b.WriteString(ps)
	if runtime.GOOS == "darwin" {
		cwd, ok := probe(ctx, "lsof", "-w", "-d", "cwd", "-Fn")
		if !ok {
			return ""
		}
		b.WriteString(cwd)
	} else {
		paths, _ := filepath.Glob("/proc/[0-9]*/cwd")
		for _, p := range paths {
			if v, e := os.Readlink(p); e == nil {
				b.WriteString("\n" + v)
			}
		}
	}
	for _, dir := range []string{filepath.Join(n.Home, ".config/systemd/user"), "/etc/systemd/system", filepath.Join(n.Home, "Library/LaunchAgents")} {
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, e error) error {
			if e == nil && d.Type().IsRegular() {
				if data, e := os.ReadFile(p); e == nil {
					b.Write(data)
				}
			}
			return nil
		})
	}
	for _, v := range n.Settings().Data {
		b.WriteString("\n" + v)
	}
	return b.String()
}
func oldFolder(p string, cut time.Time) bool {
	info, e := os.Lstat(p)
	if e != nil || !info.IsDir() {
		return false
	}
	return filepath.WalkDir(p, func(f string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		i, e := d.Info()
		if e != nil {
			return e
		}
		if i.ModTime().After(cut) {
			return errors.New("recently used")
		}
		return nil
	}) == nil
}
func git(ctx context.Context, p string, args ...string) (string, bool) {
	return probe(ctx, append([]string{"git", "--no-optional-locks", "-C", p}, args...)...)
}

var SavedEnv func(context.Context, *node.Node, string, string) bool

// Idle offers what unused worktrees left running, as servers or databases.
var Idle func(ctx context.Context, n *node.Node, offer func(kind, root, label string, do func() error)) error

func removable(ctx context.Context, root string, nodes ...*node.Node) (string, bool) {
	common, ok := git(ctx, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if !ok || filepath.Base(common) != ".git" || filepath.Dir(common) == root {
		return "", false
	}
	main := filepath.Dir(common)
	trees, ok := git(ctx, main, "worktree", "list", "--porcelain", "-z")
	if !ok {
		return "", false
	}
	found := false
	for block := range strings.SplitSeq(trees, "\x00\x00") {
		if strings.HasPrefix(block, "worktree "+root+"\x00") && !strings.Contains(block, "\x00locked") {
			found = true
		}
	}
	if !found {
		return "", false
	}
	status, ok := git(ctx, root, "status", "--porcelain", "--ignored", "--untracked-files=normal")
	if !ok {
		return "", false
	}
	for _, line := range strings.Split(status, "\n") {
		if line == "" {
			continue
		}
		file, ignored := strings.CutPrefix(line, "!! ")
		if !ignored || len(nodes) == 0 || SavedEnv == nil || !SavedEnv(ctx, nodes[0], root, file) {
			return "", false
		}
	}
	flags, ok := git(ctx, root, "ls-files", "-v", "-z")
	for line := range strings.SplitSeq(flags, "\x00") {
		if line != "" && !strings.HasPrefix(line, "H ") {
			return "", false
		}
	}
	if !ok {
		return "", false
	}
	ahead, ok := git(ctx, root, "rev-list", "--count", "HEAD", "--not", "--remotes")
	return main, ok && ahead == "0"
}
func cleanup(ctx context.Context, n *node.Node, dry bool, say func(string, ...any)) error {
	var problems []error
	keep := n.Me().Keep
	if slices.Contains(keep, "all") {
		say("Cleaning is off for this machine.")
		return nil
	}
	total, free := disk(n.Home)
	scale := 1
	if free*100 < 15*total {
		scale = 3
	}
	before := func(days int) time.Time {
		return time.Now().Add(-time.Duration(days) * 24 * time.Hour / time.Duration(scale))
	}
	active := used(ctx, n)
	protected := func(p string) bool {
		if active == "" || strings.Contains(active, p) {
			return true
		}
		if rel, ok := n.FromHome(p); ok && strings.Contains(active, rel) {
			return true
		}
		return keptPath(n.Home, p, keep)
	}
	act := func(label string, f func() error) {
		say("%s", label)
		if !dry {
			if e := f(); e != nil {
				problems = append(problems, fmt.Errorf("%s: %w", label, e))
			}
		}
	}
	removeDir := func(p string, cut time.Time) {
		real, e := filepath.EvalSymlinks(p)
		if e != nil || real != p || protected(p) || !oldFolder(p, cut) {
			return
		}
		act("remove "+p, func() error { return os.RemoveAll(p) })
	}
	trees, e := t3.Worktrees(ctx, n)
	if e != nil {
		problems = append(problems, errors.New("could not check T3 worktrees. Kept them all"))
	} else {
		for root, needed := range trees {
			if needed || !filepath.IsAbs(root) || protected(root) {
				continue
			}
			if info, e := os.Lstat(filepath.Join(root, ".git")); e != nil || !info.Mode().IsRegular() {
				continue
			}
			gitdir, ok := git(ctx, root, "rev-parse", "--absolute-git-dir")
			if !ok || !oldFolder(gitdir, before(1)) {
				continue
			}
			dependencies(ctx, root, before(14), removeDir, true)
			if !oldFolder(root, before(1)) {
				continue
			}
			main, ok := removable(ctx, root, n)
			if !ok {
				continue
			}
			act("remove worktree "+root, func() error {
				latest, e := t3.Worktrees(ctx, n)
				if v, known := latest[root]; e != nil || !known || v {
					return errors.New("T3 may still need it")
				}
				if _, ok := removable(ctx, root, n); !ok {
					return errors.New("worktree changed")
				}
				if _, ok := git(ctx, main, "worktree", "remove", "--", root); !ok {
					return errors.New("Git kept the worktree")
				}
				return nil
			})
		}
	}
	if Idle != nil {
		if e := Idle(ctx, n, func(kind, root, label string, do func() error) {
			if !slices.Contains(keep, kind) && !keptPath(n.Home, root, keep) {
				act(label, do)
			}
		}); e != nil {
			problems = append(problems, errors.New("could not check for unused worktrees. Left their servers and databases alone"))
		}
	}
	for _, pattern := range []string{"code/*/.git", "code/*/*/.git", "code/github/*/*/.git"} {
		paths, _ := filepath.Glob(filepath.Join(n.Home, pattern))
		for _, g := range paths {
			root := filepath.Dir(g)
			if st, e := os.Lstat(g); e != nil || !st.IsDir() || protected(root) {
				continue
			}
			cut := time.Now().Add(-60 * 24 * time.Hour)
			if st, e := os.Stat(filepath.Join(g, "logs/HEAD")); e == nil && st.ModTime().Before(cut) {
				dependencies(ctx, root, cut, removeDir, false)
			}
		}
	}
	tmp := filepath.Join(n.Home, "tmp")
	home, _ := os.UserHomeDir()
	if home == n.Home {
		tmp = os.TempDir()
	}
	paths, _ := filepath.Glob(filepath.Join(tmp, "claude-*/*/*"))
	session := regexp.MustCompile("^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$")
	for _, p := range paths {
		if session.MatchString(filepath.Base(p)) {
			removeDir(p, time.Now().Add(-7*24*time.Hour))
		}
	}
	// macOS commonly spells /private/var/folders as /var/folders in TMPDIR.
	// Check both names for active or protected builds, never follow a child link.
	base := tmp
	if runtime.GOOS == "darwin" && home == n.Home {
		if real, err := filepath.EvalSymlinks(tmp); err == nil {
			base = real
		}
	}
	for _, pattern := range []string{"go-build*", "lynk-test-*"} { // builds and tests that were stopped
		paths, _ := filepath.Glob(filepath.Join(tmp, pattern))
		for _, p := range paths {
			if base != tmp {
				if protected(p) {
					continue
				}
				p = filepath.Join(base, filepath.Base(p))
			}
			if st, e := os.Lstat(p); e == nil && st.IsDir() && owned(st) {
				removeDir(p, time.Now().Add(-24*time.Hour))
			}
		}
	}
	if runtime.GOOS == "darwin" {
		if !slices.Contains(keep, "xcode") {
			paths, _ = filepath.Glob(filepath.Join(n.Home, "Library/Developer/Xcode/DerivedData/*/info.plist"))
			for _, p := range paths {
				removeDir(filepath.Dir(p), before(7))
			}
		}
	}
	if !slices.Contains(keep, "go") {
		// Go forgets a build after five days without use. That is too long for a busy machine.
		cache := filepath.Join(n.Home, ".cache/go-build")
		if runtime.GOOS == "darwin" {
			cache = filepath.Join(n.Home, "Library/Caches/go-build")
		}
		if old, size := oldBuilds(cache, before(2)); size > 0 && !keptPath(n.Home, cache, keep) {
			act(fmt.Sprintf("remove %.1f GB of old Go builds", float64(size)/1e9), func() error {
				var failed error
				for _, p := range old {
					if e := os.Remove(p); e != nil && !errors.Is(e, os.ErrNotExist) {
						failed = e
					}
				}
				return failed
			})
		}
	}
	if _, freeNow := disk(n.Home); !dry && freeNow < min(total/10, 20e9) {
		problems = append(problems, errors.New("disk space is still low. Check large files"))
	}
	if home != n.Home {
		return errors.Join(problems...)
	}
	for _, args := range [][]string{{"pnpm", "store", "prune"}, {"uv", "cache", "prune"}, {"xcrun", "simctl", "delete", "unavailable"}} {
		if args[0] == "xcrun" && slices.Contains(keep, "xcode") || runtime.GOOS == "darwin" && args[0] == "pnpm" || runtime.GOOS != "darwin" && args[0] == "xcrun" || slices.Contains(keep, args[0]) {
			continue
		}
		if _, e := exec.LookPath(args[0]); e != nil {
			continue
		}
		act(strings.Join(args, " "), func() error {
			cmd := exec.CommandContext(ctx, args[0], args[1:]...)
			cmd.Dir = n.Home
			return cmd.Run()
		})
	}
	if !slices.Contains(keep, "docker") {
		if _, e := docker.Output(ctx, n, "info", "--format", "{{.ServerVersion}}"); e == nil {
			act("docker builder prune", func() error {
				_, e := docker.Output(ctx, n, "builder", "prune", "-af", "--filter", fmt.Sprintf("until=%dh", 72/scale))
				if e != nil {
					return errors.New("Docker could not clean the cache")
				}
				return nil
			})
			if !slices.Contains(keep, "images") {
				scope := "dangling and LYNK images"
				if n.Me().AllImages {
					scope = "all unused images except the current converter"
				}
				act("docker image prune — "+scope, func() error { return cleanImages(ctx, n, before(14)) })
			}
		}
	}
	return errors.Join(problems...)
}

// oldBuilds finds results Go has not used since cut. Go marks what it uses, and builds again what is missing.
func oldBuilds(cache string, cut time.Time) (old []string, size int64) {
	paths, _ := filepath.Glob(filepath.Join(cache, "[0-9a-f][0-9a-f]", "*-[ad]"))
	for _, p := range paths {
		if st, e := os.Lstat(p); e == nil && st.Mode().IsRegular() && st.ModTime().Before(cut) {
			old, size = append(old, p), size+st.Size()
		}
	}
	return old, size
}
func owned(st os.FileInfo) bool {
	s, ok := st.Sys().(*syscall.Stat_t)
	return ok && int(s.Uid) == os.Getuid()
}
func dependencies(ctx context.Context, root string, cut time.Time, remove func(string, time.Time), worktree bool) {
	status, ok := git(ctx, root, "status", "--porcelain")
	if !ok || status != "" {
		return
	}
	raw, ok := git(ctx, root, "ls-files", "-o", "-i", "--exclude-standard", "--directory", "--no-empty-directory", "-z")
	if !ok {
		return
	}
	for p := range strings.SplitSeq(raw, "\x00") {
		if !filepath.IsLocal(p) || !strings.HasSuffix(p, "/") {
			continue
		}
		name := filepath.Base(filepath.Clean(p))
		if slices.Contains([]string{"node_modules", ".next", ".turbo", ".expo", "Pods"}, name) || worktree && (name == "dist" || name == "build") {
			if files, ok := git(ctx, root, "ls-files", "--", p); ok && files == "" {
				remove(filepath.Join(root, p), cut)
			}
		}
	}
}

func validKeep(k string) bool {
	return slices.Contains([]string{"all", "servers", "databases", "docker", "images", "go", "pnpm", "uv", "xcrun", "xcode"}, k) || strings.Contains(k, "/") && (filepath.IsAbs(k) || filepath.IsLocal(k))
}
func keptPath(home, p string, keep []string) bool {
	for _, k := range keep {
		if !strings.Contains(k, "/") {
			continue
		}
		if !filepath.IsAbs(k) {
			k = filepath.Join(home, strings.TrimPrefix(k, "~/"))
		}
		k = filepath.Clean(k)
		if k == "/" || strings.HasPrefix(p+"/", k+"/") || strings.HasPrefix(k+"/", p+"/") {
			return true
		}
	}
	return false
}

type imageInfo struct {
	ID       string
	RepoTags []string
	Created  time.Time
	Config   struct{ Labels map[string]string }
}

func (i imageInfo) eligible(all bool, cut time.Time) bool {
	if i.Created.IsZero() || i.Created.After(cut) || slices.Contains(i.RepoTags, "ghcr.io/getlynk/lynk-convert:"+node.Version) {
		return false
	}
	labels := i.Config.Labels
	_, owned := labels["lynk"]
	return all || len(i.RepoTags) == 0 || owned || strings.HasPrefix(labels["com.docker.compose.project"], "lynk-")
}
func cleanImages(ctx context.Context, n *node.Node, cut time.Time) error {
	ids, e := docker.Output(ctx, n, "image", "ls", "--quiet", "--no-trunc")
	if e != nil {
		return errors.New("cannot list Docker images")
	}
	all := n.Me().AllImages
	seen := map[string]bool{}
	for _, id := range strings.Fields(ids) {
		if seen[id] {
			continue
		}
		seen[id] = true
		raw, e := docker.Output(ctx, n, "image", "inspect", id)
		var info []imageInfo
		if e != nil || json.Unmarshal([]byte(raw), &info) != nil || len(info) != 1 || !info[0].eligible(all, cut) {
			continue
		}
		// No force and no parent removal. Docker refuses images still in use.
		_, _ = docker.Output(ctx, n, "image", "rm", "--no-prune", id)
	}
	return ctx.Err()
}
