package disk

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/node"
	"go.yaml.in/yaml/v3"
)

var probeTimeout = 30 * time.Second
var dockerInfoTimeout = 10 * time.Second
var dockerDfTimeout = time.Minute
var dockerPruneTimeout = 10 * time.Minute
var command = func(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	b, e := cmd.Output()
	return string(b), e
}

func probe(ctx context.Context, name string, args ...string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	s, e := command(ctx, name, args...)
	return s, e == nil && ctx.Err() == nil
}

var outputOn = func(ctx context.Context, n *node.Node, host string, args ...string) (string, error) {
	// A helper started by Docker can keep its output pipe open after Docker exits.
	cmd := docker.CommandOn(ctx, n, host, args...)
	cmd.WaitDelay = time.Second
	raw, e := cmd.Output()
	return strings.TrimSpace(string(raw)), e
}

func local(host string) bool { return strings.HasPrefix(host, "unix:///") }
func dockerCall(ctx context.Context, n *node.Node, timeout time.Duration, host string, args ...string) (string, error) {
	if !local(host) {
		return "", errors.New("requires a local Docker socket")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	s, e := outputOn(ctx, n, host, args...)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return s, e
}

type activity struct {
	Unknown, DockerUnreachable bool
	text                       string
	binds                      []string
	tools                      map[string][]string
	engines                    []docker.Engine
}

func pathMatches(haystack, target string) bool {
	if target == "" {
		return false
	}
	for start := 0; start < len(haystack); {
		i := strings.Index(haystack[start:], target)
		if i < 0 {
			return false
		}
		i += start
		end := i + len(target)
		prevOK := i == 0
		if !prevOK {
			ch := haystack[i-1]
			if !strings.HasPrefix(target, "/") {
				prevOK = strings.ContainsRune(" \t\r\n='\"(:;,<[{", rune(ch))
			} else if ch == '/' {
				prevOK = i >= 7 && haystack[i-7:i] == "file://"
			} else if i >= 2 && haystack[i-2] == '-' && ((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')) && (i == 2 || strings.ContainsRune(" \t\r\n='\"(", rune(haystack[i-3]))) {
				prevOK = true
			} else {
				prevOK = !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '.')
			}
		}
		nextOK := end == len(haystack) || strings.ContainsRune("/ \t\r\n'\":,;)<>]}", rune(haystack[end]))
		if prevOK && nextOK {
			return true
		}
		start = i + 1
	}
	return false
}
func (a activity) busy(home, p string) bool {
	if a.Unknown || pathMatches(a.text, p) {
		return true
	}
	if rel, e := filepath.Rel(home, p); e == nil && filepath.IsLocal(rel) && rel != "." {
		if pathMatches(a.text, "~/"+rel) || pathMatches(a.text, "./"+rel) || strings.Contains(rel, "/") && pathMatches(a.text, rel) {
			return true
		}
	}
	for _, b := range a.binds {
		if within(p, b) || within(b, p) {
			return true
		}
	}
	return false
}
func (a activity) running(names string) bool {
	for _, name := range strings.Fields(names) {
		if len(a.tools[name]) > 0 {
			return true
		}
	}
	return false
}
func unitText(dir, raw string) string {
	if strings.HasSuffix(dir, "LaunchAgents") {
		return raw
	}
	var kept []string
	for line := range strings.Lines(raw) {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, ";") || strings.HasPrefix(t, "[") || strings.HasPrefix(t, "Description=") || strings.HasPrefix(t, "Documentation=") {
			continue
		}
		kept = append(kept, strings.TrimRight(line, "\r\n"))
	}
	return strings.Join(kept, "\n")
}
func units(home string, visit func(string)) {
	for _, dir := range []string{filepath.Join(home, ".config/systemd/user"), "/etc/systemd/system", "/usr/lib/systemd/system", filepath.Join(home, "Library/LaunchAgents"), "/Library/LaunchAgents"} {
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, e error) error {
			if e == nil && d.Type().IsRegular() {
				if b, e := os.ReadFile(p); e == nil {
					visit(unitText(dir, string(b)))
				}
			}
			return nil
		})
	}
}
func expandHome(s, home string) string {
	if home == "" {
		return s
	}
	r := strings.NewReplacer("%h", home, "${HOME}", home, "$HOME", home)
	return r.Replace(s)
}
func inspectUse(ctx context.Context, n *node.Node, containers bool) activity {
	a := activity{tools: map[string][]string{}}
	var b strings.Builder
	add := func(s string) {
		b.WriteString(expandHome(s, n.Home))
		b.WriteByte('\n')
	}
	ps, ok := probe(ctx, "ps", "-axww", "-o", "args=")
	if !ok || strings.TrimSpace(ps) == "" {
		a.Unknown = true
		return a
	}
	add(ps)
	pids, ok := probe(ctx, "ps", "-axww", "-o", "pid=,args=")
	if !ok || strings.TrimSpace(pids) == "" {
		a.Unknown = true
		return a
	}
	tools := strings.Fields("xcodebuild Xcode clang swiftc SWBBuildService GradleDaemon gradlew qemu-system- npm npm-cli.js pnpm yarn bun npx metro expo go compile link ShipIt claude uv uvx pip pip3 brew pod")
	for line := range strings.SplitSeq(pids, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		for _, arg := range f[1:] {
			base := filepath.Base(arg)
			if strings.HasPrefix(arg, "-") {
				continue
			}
			for _, tool := range tools {
				if base == tool || strings.HasPrefix(base, tool+".") || tool == "yarn" && strings.HasPrefix(base, "yarn-") || tool == "GradleDaemon" && strings.HasSuffix(base, ".GradleDaemon") || tool == "qemu-system-" && strings.HasPrefix(base, tool) {
					a.tools[tool] = append(a.tools[tool], f[0])
				}
			}
		}
	}
	if cron, ok := probe(ctx, "crontab", "-l"); ok {
		for line := range strings.Lines(cron) {
			t := strings.TrimSpace(line)
			if t != "" && !strings.HasPrefix(t, "#") {
				add(t)
			}
		}
	}
	cfg := n.Settings()
	projectDir := func(name string) string {
		if name == "" {
			return ""
		}
		var p struct{ Dir string }
		if raw, ok := cfg.Data["projects/"+name+".yaml"]; ok {
			_ = yaml.Unmarshal([]byte(raw), &p)
		}
		if p.Dir == "" {
			p.Dir = "code/" + name
		}
		if filepath.IsAbs(p.Dir) {
			return p.Dir
		}
		return filepath.Join(n.Home, p.Dir)
	}
	addDir := func(d string) {
		if d == "" {
			return
		}
		add(d)
		if !filepath.IsAbs(d) && n.Home != "" {
			add(filepath.Join(n.Home, d))
		}
	}
	for _, c := range cfg.Crons() {
		if c.On != n.Name {
			continue
		}
		addDir(c.Dir)
		if c.Command != "" {
			add(c.Command)
		}
		if d := projectDir(c.Project); d != "" {
			add(d)
		}
	}
	for _, h := range cfg.Hooks() {
		if h.On != n.Name {
			continue
		}
		addDir(h.Dir)
		if h.Command != "" {
			add(h.Command)
		}
		if d := projectDir(h.Project); d != "" {
			add(d)
		}
	}
	for file, raw := range cfg.Data {
		if filepath.Dir(file) != "sites" || filepath.Ext(file) != ".yaml" {
			continue
		}
		var s struct {
			On   string
			Dir  string
			Data []struct{ Host string }
		}
		if yaml.Unmarshal([]byte(raw), &s) != nil || s.On != n.Name {
			continue
		}
		addDir(s.Dir)
		base := s.Dir
		if base != "" && !filepath.IsAbs(base) && n.Home != "" {
			base = filepath.Join(n.Home, base)
		}
		for _, d := range s.Data {
			if d.Host != "" {
				add(d.Host)
				if !filepath.IsAbs(d.Host) && base != "" {
					add(filepath.Join(base, d.Host))
				}
			}
		}
	}
	if cwd, e := os.Getwd(); e == nil {
		for p := node.Real(cwd); p != "/"; p = filepath.Dir(p) {
			add(p)
		}
	} else {
		a.Unknown = true
	}
	if runtime.GOOS == "darwin" {
		s, ok := probe(ctx, "lsof", "-nP", "-w", "-Fn")
		if !ok || strings.TrimSpace(s) == "" {
			a.Unknown = true
		}
		for line := range strings.SplitSeq(s, "\n") {
			if strings.HasPrefix(line, "n/") {
				add(line[1:])
			}
		}
	} else {
		if _, err := os.Readlink("/proc/self/cwd"); err != nil {
			a.Unknown = true
		}
		for _, pattern := range []string{"/proc/[0-9]*/cwd", "/proc/[0-9]*/fd/*"} {
			paths, _ := filepath.Glob(pattern)
			for _, p := range paths {
				if s, e := os.Readlink(p); e == nil && filepath.IsAbs(s) {
					add(s)
				} else if os.IsPermission(e) {
					// Some user services hide their working directory and open files
					// while still exposing their command line.
					pid, _, _ := strings.Cut(strings.TrimPrefix(p, "/proc/"), "/")
					dir := filepath.Join("/proc", pid)
					if st, err := os.Stat(dir); err == nil && isOwnUID(st) {
						if args, err := os.ReadFile(filepath.Join(dir, "cmdline")); os.IsPermission(err) {
							a.Unknown = true
						} else if err == nil {
							add(strings.ReplaceAll(string(args), "\x00", " "))
						}
					}
				}
			}
		}
	}
	units(n.Home, add)
	a.text = b.String()
	if !containers {
		return a
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	a.engines, a.DockerUnreachable = docker.Engines(ctx, n)
	for _, engine := range a.engines {
		if !local(engine.Host) {
			continue
		}
		ids, e := dockerCall(ctx, n, probeTimeout, engine.Host, "ps", "-aq")
		if e != nil {
			a.DockerUnreachable = true
			continue
		}
		if strings.TrimSpace(ids) == "" {
			continue
		}
		args := append([]string{"inspect", "--format", "{{json .Mounts}}"}, strings.Fields(ids)...)
		s, e := dockerCall(ctx, n, probeTimeout, engine.Host, args...)
		lines := strings.Split(strings.TrimSpace(s), "\n")
		if e != nil || len(lines) != len(strings.Fields(ids)) {
			a.DockerUnreachable = true
			continue
		}
		for _, line := range lines {
			var mounts []struct{ Type, Source string }
			if json.Unmarshal([]byte(line), &mounts) != nil {
				a.DockerUnreachable = true
				continue
			}
			for _, m := range mounts {
				if m.Type == "bind" {
					src := m.Source
					if runtime.GOOS == "darwin" && strings.HasPrefix(src, "/host_mnt/") {
						src = strings.TrimPrefix(src, "/host_mnt")
					}
					if !filepath.IsAbs(src) {
						a.DockerUnreachable = true
					} else {
						a.binds = append(a.binds, node.Real(src))
					}
				}
			}
		}
	}
	a.DockerUnreachable = a.DockerUnreachable || ctx.Err() != nil
	return a
}
func isOwnUID(st os.FileInfo) bool { return int(st.Sys().(*syscall.Stat_t).Uid) == os.Getuid() }
func ModAndChangeOld(p string, cut time.Time) bool {
	st, e := os.Lstat(p)
	return e == nil && st.ModTime().Before(cut) && statCtime(st).Before(cut)
}
func release(name string) bool {
	for _, suffix := range []string{".aab", ".apk", ".ipa", ".xcarchive", ".dSYM", "mapping.txt"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}
func noReleaseFiles(p string) bool {
	return filepath.WalkDir(p, func(path string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if release(d.Name()) {
			return errors.New("release file")
		}
		return nil
	}) == nil
}
func git(ctx context.Context, root string, args ...string) (string, bool) {
	s, ok := probe(ctx, "git", append([]string{"--no-optional-locks", "--literal-pathspecs", "-C", root}, args...)...)
	return strings.TrimSuffix(s, "\n"), ok
}
func ignored(ctx context.Context, root, p string) bool {
	rel, e := filepath.Rel(root, p)
	if e != nil || !filepath.IsLocal(rel) || rel == "." {
		return false
	}
	files, ok := git(ctx, root, "ls-files", "-z", "--", rel)
	if !ok || files != "" {
		return false
	}
	// check-ignore does not support --literal-pathspecs.
	_, ok = probe(ctx, "git", "--no-optional-locks", "-C", root, "check-ignore", "-q", "--", rel+"/")
	return ok && noReleaseFiles(p)
}

var disposable = strings.Fields("node_modules .next .turbo .expo Pods __pycache__ .ruff_cache .pytest_cache")

func merged(ctx context.Context, root string) bool {
	base, ok := git(ctx, root, "symbolic-ref", "refs/remotes/origin/HEAD")
	if !ok {
		base = "refs/heads/main"
		if _, ok = git(ctx, root, "rev-parse", "--verify", base); !ok {
			base = "refs/heads/master"
		}
	}
	if _, ok = git(ctx, root, "merge-base", "--is-ancestor", "HEAD", base); ok {
		return true
	}
	if _, ok = git(ctx, root, "symbolic-ref", "-q", "HEAD"); !ok {
		return false
	}
	tree, ok := git(ctx, root, "rev-parse", "--verify", base+"^{tree}")
	if !ok {
		return false
	}
	result, ok := git(ctx, root, "merge-tree", "--write-tree", base, "HEAD")
	return ok && result == tree
}

// Returns the main checkout and the safest eligible tier's target.
func removableWorktree(ctx context.Context, n *node.Node, root string, open bool) (string, string) {
	common, ok := git(ctx, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	main := filepath.Dir(common)
	if !ok || filepath.Base(common) != ".git" || main == root {
		return "", ""
	}
	trees, ok := git(ctx, main, "worktree", "list", "--porcelain", "-z")
	found := false
	for block := range strings.SplitSeq(trees, "\x00\x00") {
		if strings.HasPrefix(block, "worktree "+root+"\x00") && !strings.Contains(block, "\x00locked") {
			found = true
		}
	}
	if !ok || !found {
		return "", ""
	}
	status, ok := git(ctx, root, "status", "--porcelain", "-z", "--ignored", "--untracked-files=normal", "--ignore-submodules=none")
	if !ok {
		return "", ""
	}
	gone := 0
	for line := range strings.SplitSeq(status, "\x00") {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, " D ") {
			gone++
			continue
		}
		file, ignored := strings.CutPrefix(line, "!! ")
		if !ignored {
			return "", ""
		}
		if strings.HasSuffix(file, "/") && slices.Contains(disposable, filepath.Base(file)) {
			continue
		}
		if SavedEnv != nil && SavedEnv(ctx, n, root, file) {
			continue
		}
		return "", ""
	}
	flags, ok := git(ctx, root, "ls-files", "-v", "-z")
	if !ok {
		return "", ""
	}
	count := 0
	for line := range strings.SplitSeq(flags, "\x00") {
		if line != "" {
			if !strings.HasPrefix(line, "H ") {
				return "", ""
			}
			count++
		}
	}
	ahead, ok := git(ctx, root, "rev-list", "--count", "HEAD", "--not", "--remotes")
	if !ok || ((ahead != "0" || open) && !merged(ctx, root)) {
		return "", ""
	}
	if gone > 0 {
		if gone*10 < count*9 {
			return "", ""
		}
		return main, "worktrees-broken"
	}
	if open {
		return main, "worktrees-merged"
	}
	return main, "worktrees"
}
