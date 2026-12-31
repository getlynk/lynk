package disk

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/node"
)

const jsTools = "npm pnpm yarn bun npx metro expo"
const buildTools = "xcodebuild Xcode clang swiftc SWBBuildService GradleDaemon gradlew qemu-system- ShipIt " + jsTools

func (b *planner) temporary() {
	base := tmp(b.n)
	if b.o.TmpOnly {
		base = "/tmp"
	}
	for _, p := range glob(base, "*") {
		name := filepath.Base(p)
		switch {
		case name == "metro-cache" || name == "node-compile-cache" || strings.HasPrefix(name, "tsx-") || name == ".pnpm-store":
			if name == ".pnpm-store" && (runtime.GOOS != "linux" || slices.Contains(b.m.Keep, "pnpm")) {
				continue
			}
			b.file("tmp-caches", "safe", p, b.hours(168, 24, 1), jsTools, nil, nil)
		case strings.HasPrefix(name, "go-build") || strings.HasPrefix(name, "lynk-test-"):
			if !strings.HasSuffix(name, "-ports") && !strings.HasSuffix(name, ".lock") {
				b.file("tmp-tests", "safe", p, b.hours(24, 6, 1), "go compile link", nil, nil)
			}
		}
	}
	session := regexp.MustCompile("^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$")
	for _, p := range glob(base, fmt.Sprintf("claude-%d/*/*", os.Getuid())) {
		if session.MatchString(filepath.Base(p)) {
			b.file("tmp-agents", "safe", p, b.hours(168, 48, 12), "", func(ctx context.Context, a activity) bool { return !strings.Contains(a.text, filepath.Base(p)) }, nil)
		}
	}
}
func orphan(n *node.Node, p string) bool {
	data, e := os.ReadFile(n.State("servers.json"))
	if os.IsNotExist(e) {
		return true
	}
	var servers []struct{ Name, Dir string }
	if e != nil || json.Unmarshal(data, &servers) != nil {
		return false
	}
	for _, s := range servers {
		if s.Name == "" || filepath.Base(p) == fmt.Sprintf("%x.log", sha256.Sum256([]byte(s.Name+"\x00"+s.Dir))) {
			return false
		}
	}
	return true
}
func (b *planner) tool(target, tier, tools, name string, args ...string) {
	if !isRealHome(b.n) {
		return
	}
	if _, e := exec.LookPath(name); e != nil || !b.wants(target, tier) || b.a.running(tools) {
		return
	}
	// Resolve the tool's own cache location before allowing a global prune.
	location := func(ctx context.Context) string {
		switch name {
		case "xcrun":
			return filepath.Join(b.n.Home, "Library/Developer/CoreSimulator")
		case "uv", "pnpm":
			query := []string{"cache", "dir"}
			if name == "pnpm" {
				query = []string{"store", "path"}
			}
			s, ok := probe(ctx, name, query...)
			if ok {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	p := location(b.ctx)
	if !b.allowed(p) || node.Real(p) != p || b.a.busy(b.n.Home, p) {
		return
	}
	b.offer(Item{Target: target, Tier: tier, Path: p, Why: strings.Join(append([]string{name}, args...), " ")}, func(ctx context.Context) error {
		a := inspectUse(ctx, b.n, false)
		if a.busy(b.n.Home, p) || a.running(tools) || location(ctx) != p || !b.allowed(p) || node.Real(p) != p {
			return changed
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		_, e := command(ctx, name, args...)
		return e
	})
}
func (b *planner) caches() {
	home := b.n.Home
	for _, p := range glob(b.n.State("logs"), "*.log") {
		if regexp.MustCompile("^[a-f0-9]{64}\\.log$").MatchString(filepath.Base(p)) {
			b.file("server-logs", "safe", p, 14*day, "", func(context.Context, activity) bool { return orphan(b.n, p) }, nil)
		}
	}
	if runtime.GOOS == "darwin" && !slices.Contains(b.m.Keep, "xcode") {
		for _, root := range glob(home, "Library/Developer/Xcode/DerivedData/*") {
			guard := func(ctx context.Context, a activity) bool {
				s, ok := probe(ctx, "plutil", "-extract", "WorkspacePath", "raw", "-o", "-", filepath.Join(root, "info.plist"))
				path := strings.TrimSpace(s)
				if !ok || !filepath.IsAbs(path) || within(path, "/Volumes") {
					return false
				}
				_, e := os.Stat(path)
				return os.IsNotExist(e) && noReleaseFiles(root)
			}
			if b.file("xcode-orphans", "safe", root, day, buildTools, guard, nil) {
				continue
			}
			for _, dir := range []string{"Build/Intermediates.noindex", "Index.noindex", "ModuleCache.noindex", "SDKExplicitPrecompiledModules"} {
				p := filepath.Join(root, dir)
				b.file("xcode-builds", "safe", p, b.warm(), buildTools, func(context.Context, activity) bool { return noReleaseFiles(p) }, nil)
			}
		}
		if !slices.Contains(b.m.Keep, "xcrun") {
			b.tool("simulators-broken", "safe", buildTools, "xcrun", "simctl", "delete", "unavailable")
		}
	}
	if !slices.Contains(b.m.Keep, "go") {
		b.goCache()
	}
	if runtime.GOOS == "linux" {
		b.tool("pnpm", "safe", jsTools, "pnpm", "store", "prune")
	}
	b.tool("uv", "safe", "uv", "uv", "cache", "prune")
	if b.o.Tier != "moderate" {
		return
	}
	for _, cache := range []struct{ name, pattern, tools string }{
		{"gradle", ".gradle/caches/*/transforms", buildTools}, {"npm", ".npm/_cacache", jsTools}, {"bun", ".bun/install/cache", jsTools}, {"pip", ".cache/pip", "pip uv"}, {"pip", "Library/Caches/pip", "pip uv"}, {"cocoapods", "Library/Caches/CocoaPods", "pod " + buildTools}, {"homebrew", "Library/Caches/Homebrew", "brew clang"},
	} {
		age := b.hours(336, 168, 24)
		if cache.name == "gradle" {
			age = b.hours(168, 168, 24)
		}
		for _, p := range glob(home, cache.pattern) {
			b.file(cache.name, "moderate", p, age, cache.tools, nil, nil)
		}
	}
	if !slices.Contains(b.m.Keep, "go") {
		s, ok := probe(b.ctx, "go", "env", "GOMODCACHE")
		p := strings.TrimSpace(s)
		if ok && within(p, home) && strings.HasSuffix(p, "/pkg/mod") && b.allowed(p) && !b.a.busy(home, p) {
			if _, old := checkTree(b.ctx, p, b.now.Add(-b.hours(168, 168, 24)), nil); old {
				b.file("go-modules", "moderate", p, b.hours(168, 168, 24), "go compile link", nil, func(ctx context.Context) error {
					v, ok := probe(ctx, "go", "env", "GOMODCACHE")
					if !ok || strings.TrimSpace(v) != p {
						return changed
					}
					ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
					defer cancel()
					_, e := command(ctx, "go", "clean", "-modcache")
					return e
				})
			}
		}
	}
	for _, dir := range []string{".cache/ms-playwright", "Library/Caches/ms-playwright"} {
		base := filepath.Join(home, dir)
		for _, p := range glob(base, "*") {
			match := regexp.MustCompile("^([a-z_]+)-([0-9]+)$").FindStringSubmatch(filepath.Base(p))
			if match == nil {
				continue
			}
			b.file("playwright", "moderate", p, b.warm(), jsTools, func(context.Context, activity) bool {
				links, e := os.ReadDir(filepath.Join(base, ".links"))
				if e != nil {
					return false
				}
				for _, link := range links {
					data, e := os.ReadFile(filepath.Join(base, ".links", link.Name()))
					if e != nil {
						return false
					}
					path := strings.TrimSpace(string(data))
					if !filepath.IsAbs(path) {
						return false
					}
					if runtime.GOOS == "darwin" && darwinProtected(b.n.Home, path) {
						return false
					}
					raw, e := os.ReadFile(filepath.Join(path, "browsers.json"))
					if os.IsNotExist(e) {
						continue
					}
					if e != nil || !json.Valid(raw) || !strings.Contains(string(raw), "\"browsers\"") || strings.Contains(string(raw), match[2]) {
						return false
					}
				}
				return true
			}, nil)
		}
	}
}
func (b *planner) goCache() {
	if !b.wants("go", "safe") || b.a.running("go compile link") {
		return
	}
	s, ok := probe(b.ctx, "go", "env", "GOCACHE")
	base := strings.TrimSpace(s)
	if !ok || node.Real(base) != base || !within(base, b.n.Home) || !b.allowed(base) || b.a.busy(b.n.Home, base) {
		return
	}
	total, _ := space(base)
	capBytes := total * int64(pressure(b.p.Level, 30, 15, 5)) / 1000
	cut := b.now.Add(-b.hours(24, 24, 1))
	type entry struct {
		rel string
		st  os.FileInfo
	}
	var files []entry
	var size int64
	pattern := regexp.MustCompile("^[0-9a-f]{64}-[ad]$")
	for _, dir := range glob(base, "[0-9a-f][0-9a-f]") {
		if node.Real(dir) != dir {
			continue
		}
		for _, p := range glob(dir, "*") {
			if b.ctx.Err() != nil {
				return
			}
			st, e := os.Lstat(p)
			if e != nil || !st.Mode().IsRegular() || !isOwnUID(st) || !pattern.MatchString(st.Name()) {
				continue
			}
			size += blocks(st)
			if st.ModTime().Before(cut) && statCtime(st).Before(cut) {
				files = append(files, entry{filepath.Join(filepath.Base(dir), st.Name()), st})
			}
		}
	}
	if size <= capBytes {
		return
	}
	slices.SortFunc(files, func(a, b entry) int { return a.st.ModTime().Compare(b.st.ModTime()) })
	var c Category
	for i, f := range files {
		b.seen.add(&c, f.st)
		if size-c.Bytes <= capBytes {
			files = files[:i+1]
			break
		}
	}
	if len(files) == 0 {
		return
	}
	b.offer(Item{Target: "go", Tier: "safe", Path: base, Counted: c.Bytes, AtLeast: c.AtLeast, UpTo: c.UpTo, Why: fmt.Sprintf("%d oldest Go cache files", len(files))}, func(ctx context.Context) error {
		a := inspectUse(ctx, b.n, true)
		if a.busy(b.n.Home, base) || a.running("go compile link") || node.Real(base) != base {
			return changed
		}
		r, e := os.OpenRoot(base)
		if e != nil {
			return e
		}
		defer r.Close()
		for _, f := range files {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			st, e := r.Lstat(f.rel)
			if e != nil || !os.SameFile(st, f.st) || !isOwnUID(st) || !st.ModTime().Before(cut) || !statCtime(st).Before(cut) {
				continue
			}
			if e = r.Remove(f.rel); e != nil {
				return e
			}
		}
		return nil
	})
}
func (b *planner) docker() {
	if slices.Contains(b.m.Keep, "docker") {
		return
	}
	for _, engine := range b.a.engines {
		host := engine.Host
		if !local(host) {
			continue
		}
		root, e := dockerCall(b.ctx, b.n, dockerInfoTimeout, host, "info", "--format", "{{.DockerRootDir}}")
		if e != nil {
			b.warn("Docker did not answer. Skipped this engine")
			continue
		}
		if runtime.GOOS == "linux" && filepath.IsAbs(root) {
			if KeptPath(b.n.Home, root, b.m.Keep) || mountFor(b.ms, root).path != mountFor(b.ms, b.n.Home).path {
				b.warn("Docker storage is on a protected or separate disk")
				continue
			}
		}
		df, e := dockerCall(b.ctx, b.n, dockerDfTimeout, host, "system", "df", "--format", "{{json .}}")
		if e != nil {
			b.warn("Could not measure Docker storage")
		}
		var buildReclaim, imageReclaim int64
		for line := range strings.Lines(df) {
			var v struct{ Type, Size, Reclaimable string }
			if json.Unmarshal([]byte(line), &v) != nil {
				continue
			}
			reclaim, _, _ := strings.Cut(strings.TrimSpace(v.Reclaimable), " ")
			switch v.Type {
			case "Containers":
				b.offer(Item{Target: "docker-containers", Tier: "ask", Path: engine.Name, Why: "Containers may hold data", Counted: dockerSize(v.Size)}, nil)
			case "Build Cache":
				buildReclaim = dockerSize(reclaim)
			case "Images":
				imageReclaim = dockerSize(reclaim)
			}
		}
		hours := pressure(b.p.Level, 168, 72, 1)
		filter := fmt.Sprintf("until=%dh", hours)
		total, _ := space(b.n.Home)
		maxSpace := total * int64(pressure(b.p.Level, 50, 20, 0)) / 1000
		why := "Unused Docker builds " + filter
		if maxSpace > 0 {
			why = fmt.Sprintf("Unused Docker builds %s, cap %.1f GB", filter, float64(maxSpace)/gb)
		}
		b.offer(Item{Target: "docker-builds", Tier: "safe", Path: engine.Name, Counted: buildReclaim, UpTo: buildReclaim, Why: why}, func(ctx context.Context) error {
			args := []string{"builder", "prune", "--force", "--filter", filter}
			if maxSpace > 0 {
				if _, err := dockerCall(ctx, b.n, dockerPruneTimeout, host, append(slices.Clone(args), "--max-used-space", strconv.FormatInt(maxSpace, 10))...); err == nil {
					return nil
				} else if ctx.Err() != nil {
					return err
				}
			}
			_, e := dockerCall(ctx, b.n, dockerPruneTimeout, host, args...)
			return e
		})
		if slices.Contains(b.m.Keep, "images") {
			continue
		}
		danglingBytes := int64(0)
		seenEst := map[string]bool{}
		addEst := func(raw string, onlyDangling bool) {
			for line := range strings.Lines(raw) {
				parts := strings.Split(strings.TrimSpace(line), "\t")
				if onlyDangling && (len(parts) != 4 || parts[1] != "<none>" || parts[2] != "<none>") {
					continue
				}
				if !onlyDangling && len(parts) != 2 {
					continue
				}
				id, sizeStr := parts[0], parts[len(parts)-1]
				if !seenEst[id] {
					seenEst[id] = true
					danglingBytes += dockerSize(sizeStr)
				}
			}
		}
		if out, e := dockerCall(b.ctx, b.n, dockerInfoTimeout, host, "image", "ls", "--no-trunc", "--format", "{{.ID}}\t{{.Repository}}\t{{.Tag}}\t{{.Size}}"); e == nil {
			addEst(out, true)
		}
		if out, e := dockerCall(b.ctx, b.n, dockerInfoTimeout, host, "image", "ls", "--filter", "label=lynk", "--no-trunc", "--format", "{{.ID}}\t{{.Size}}"); e == nil {
			addEst(out, false)
		}
		if imageReclaim > 0 && danglingBytes > imageReclaim {
			danglingBytes = imageReclaim
		}
		socketPath, _ := strings.CutPrefix(host, "unix://")
		ownSocket := host == b.m.Docker
		if !ownSocket && socketPath != "" {
			if st, err := os.Stat(socketPath); err == nil {
				ownSocket = isOwnUID(st)
			}
		}
		for _, target := range []string{"docker-dangling", "docker-images"} {
			all := target == "docker-images"
			tier := "safe"
			age := b.hours(336, 120, 24)
			est := danglingBytes
			if all {
				if !b.m.AllImages || !ownSocket {
					continue
				}
				tier = "moderate"
				age = b.hours(336, 168, 72)
				est = max(0, imageReclaim-danglingBytes)
			}
			b.offer(Item{Target: target, Tier: tier, Path: engine.Name, Counted: est, UpTo: est, Why: "Unused Docker images, keeping parent layers"}, func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, dockerPruneTimeout)
				defer cancel()
				ids, e := dockerCall(ctx, b.n, probeTimeout, host, "image", "ls", "--quiet", "--no-trunc")
				if e != nil {
					return e
				}
				seen := map[string]bool{}
				for _, id := range strings.Fields(ids) {
					if seen[id] {
						continue
					}
					seen[id] = true
					raw, e := dockerCall(ctx, b.n, probeTimeout, host, "image", "inspect", id)
					var info []struct {
						Created  time.Time
						RepoTags []string
						Config   struct{ Labels map[string]string }
					}
					if e != nil || json.Unmarshal([]byte(raw), &info) != nil || len(info) != 1 {
						return errors.New("could not check Docker images")
					}
					v := info[0]
					labels := v.Config.Labels
					_, owned := labels["lynk"]
					if v.Created.IsZero() || !v.Created.Before(b.now.Add(-age)) || slices.Contains(v.RepoTags, "ghcr.io/getlynk/lynk-convert:"+node.Version) {
						continue
					}
					if !all && len(v.RepoTags) > 0 && !owned && !strings.HasPrefix(labels["com.docker.compose.project"], "lynk-") {
						continue
					}
					if _, e := dockerCall(ctx, b.n, dockerPruneTimeout, host, "image", "rm", "--no-prune", id); e != nil && ctx.Err() != nil {
						return ctx.Err()
					}
				}
				return ctx.Err()
			})
		}
	}
}
func dockerSize(s string) int64 {
	for i, u := range []string{"TB", "GB", "MB", "kB", "B"} {
		if v, ok := strings.CutSuffix(s, u); ok {
			f, _ := strconv.ParseFloat(v, 64)
			return int64(f * []float64{1e12, 1e9, 1e6, 1e3, 1}[i])
		}
	}
	return 0
}
func (b *planner) ask() {
	for target, pattern := range map[string]string{"simulators": "Library/Developer/CoreSimulator/Devices", "simulator-runtimes": "/Library/Developer/CoreSimulator/Volumes", "android-emulators": ".android/avd", "android-sdk": "Library/Android/sdk", "codex-sessions": ".codex/sessions", "journal": "/var/log/journal", "trash": ".Trash", "project-data": "code/*/data", "vscode-extensions": ".vscode/extensions", "t3-logs": ".t3/userdata/logs"} {
		if !b.wants(target, "ask") || target == "trash" && runtime.GOOS == "darwin" {
			continue
		}
		base := b.n.Home
		if filepath.IsAbs(pattern) {
			base = "/"
		}
		for _, p := range glob(base, pattern) {
			if !b.allowed(p) || node.Real(p) != p {
				continue
			}
			var c Category
			_ = filepath.WalkDir(p, func(path string, d os.DirEntry, e error) error {
				if b.ctx.Err() != nil {
					return b.ctx.Err()
				}
				if e != nil {
					return nil
				}
				if KeptPath(b.n.Home, path, b.m.Keep) || !b.allowed(path) {
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				if st, e := d.Info(); e == nil {
					b.seen.add(&c, st)
				}
				return nil
			})
			if c.Bytes > 0 && (target != "project-data" || c.Bytes > 500e6) {
				b.offer(Item{Target: target, Tier: "ask", Path: p, Counted: c.Bytes, Why: "May contain personal data or installed tools"}, nil)
			}
		}
	}
	if runtime.GOOS == "darwin" {
		if s, ok := probe(b.ctx, "tmutil", "listlocalsnapshots", "/"); ok && strings.Count(s, "com.apple.") > 0 {
			b.offer(Item{Target: "snapshots", Tier: "ask", Why: "Local restore points"}, nil)
		}
	}
}
