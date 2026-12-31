package disk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/t3"
	"go.yaml.in/yaml/v3"
)

func glob(dir, pattern string) []string {
	paths, _ := filepath.Glob(filepath.Join(dir, pattern))
	return paths
}
func (b *planner) repositories() {
	trees, e := t3.Worktrees(b.ctx, b.n)
	if e != nil && !errors.Is(e, t3.ErrNone) {
		b.warn("Could not check T3. Kept worktrees")
	}
	for root, open := range trees {
		if !b.allowed(root) || b.a.busy(b.n.Home, root) {
			continue
		}
		st, e := os.Lstat(filepath.Join(root, ".git"))
		if e != nil || !st.Mode().IsRegular() {
			continue
		}
		gitdir, ok := git(b.ctx, root, "rev-parse", "--absolute-git-dir")
		if !ok {
			continue
		}
		settled := func(ctx context.Context, a activity, age time.Duration) bool {
			cut := b.now.Add(-age)
			if a.DockerUnreachable || a.busy(b.n.Home, root) {
				return false
			}
			latest, e := t3.Worktrees(ctx, b.n)
			v, known := latest[root]
			if e != nil || !known || v != open {
				return false
			}
			used, e := t3.Used(ctx, b.n, cut)
			if e != nil {
				return false
			}
			for _, p := range used {
				if within(p, root) || within(root, p) {
					return false
				}
			}
			_, ok := checkTree(ctx, gitdir, cut, nil)
			return ok
		}
		main, target := removableWorktree(b.ctx, b.n, root, open)
		if target != "" {
			tier, age := "safe", b.hours(24, 8, 8)
			if target == "worktrees-merged" {
				tier, age = "moderate", b.hours(168, 168, 120)
			}
			if target == "worktrees-broken" {
				tier, age = "moderate", day
			}
			if b.file(target, tier, root, age, "", func(ctx context.Context, a activity) bool {
				if !settled(ctx, a, age) {
					return false
				}
				m, t := removableWorktree(ctx, b.n, root, open)
				return m == main && target == t
			}, func(ctx context.Context) error {
				if target == "worktrees-broken" {
					st, e := os.Lstat(root)
					if e != nil {
						return e
					}
					if e = removePath(root, st); e != nil {
						return e
					}
				}
				if _, ok := git(ctx, main, "worktree", "remove", "--", root); !ok {
					return errors.New("Git kept the worktree registration")
				}
				return nil
			}) {
				continue
			}
		}
		if !open {
			b.deps(root, true, func(ctx context.Context, a activity) bool { return settled(ctx, a, b.hours(24, 8, 8)) })
		}
	}
	roots := map[string]bool{}
	for _, pattern := range []string{"code/*/.git", "code/*/*/.git", "code/github/*/*/.git"} {
		for _, p := range glob(b.n.Home, pattern) {
			roots[filepath.Dir(p)] = true
		}
	}
	for file, raw := range b.n.Settings().Data {
		if filepath.Dir(file) != "projects" || filepath.Ext(file) != ".yaml" {
			continue
		}
		var v struct{ Dir string }
		if yaml.Unmarshal([]byte(raw), &v) != nil {
			continue
		}
		if v.Dir == "" {
			v.Dir = "code/" + strings.TrimSuffix(filepath.Base(file), ".yaml")
		}
		if filepath.IsLocal(v.Dir) {
			roots[filepath.Join(b.n.Home, v.Dir)] = true
		}
	}
	for root := range roots {
		if runtime.GOOS == "darwin" && darwinProtected(b.n.Home, root) {
			continue
		}
		st, e := os.Lstat(filepath.Join(root, ".git"))
		if e != nil || !st.IsDir() || !b.allowed(root) || b.a.busy(b.n.Home, root) {
			continue
		}
		b.deps(root, false, nil)
	}
}
func (b *planner) deps(root string, worktree bool, extra gate) {
	target, age := "project-deps", b.hours(2160, 1440, 1440)
	if worktree {
		target, age = "worktree-deps", b.warm()
	}
	guard := func(p string, native bool) gate {
		return func(ctx context.Context, a activity) bool {
			if a.busy(b.n.Home, root) || extra != nil && !extra(ctx, a) || !ignored(ctx, root, p) {
				return false
			}
			status, ok := git(ctx, root, "status", "--porcelain", "-z")
			if !ok || status != "" {
				return false
			}
			if !worktree && !native {
				cut := b.now.Add(-age)
				if !ModAndChangeOld(filepath.Join(root, ".git/logs/HEAD"), cut) {
					return false
				}
				files, ok := git(ctx, root, "ls-files", "-z")
				if !ok || files == "" {
					return false
				}
				for f := range strings.SplitSeq(files, "\x00") {
					if f != "" && (!filepath.IsLocal(f) || !ModAndChangeOld(filepath.Join(root, f), cut)) {
						return false
					}
				}
			}
			return true
		}
	}
	if b.wants("native-builds", "moderate") {
		for _, dir := range []string{"ios/build", "android/app/build/intermediates", "android/app/.cxx", "android/.cxx"} {
			p := filepath.Join(root, dir)
			b.file("native-builds", "moderate", p, b.hours(168, 168, 24), buildTools, guard(p, true), nil)
		}
	}
	if !b.wants(target, "safe") {
		return
	}
	raw, ok := git(b.ctx, root, "ls-files", "-o", "-i", "--exclude-standard", "--directory", "--no-empty-directory", "-z")
	if !ok {
		return
	}
	for rel := range strings.SplitSeq(raw, "\x00") {
		if !filepath.IsLocal(rel) || !strings.HasSuffix(rel, "/") {
			continue
		}
		name := filepath.Base(rel)
		if !slices.Contains(disposable, name) && !(worktree && (name == "dist" || name == "build")) {
			continue
		}
		p := filepath.Join(root, rel)
		if b.file(target, "safe", p, age, buildTools, guard(p, false), nil) && !worktree && b.o.DryRun {
			b.warn("Review project dependencies. Listing a project in settings no longer marks it active")
		}
	}
}
