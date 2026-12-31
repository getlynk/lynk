package machine

import (
	"cmp"
	"context"
	"errors"
	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/t3"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func probe(ctx context.Context, args ...string) (string, bool) {
	s, e := ask(ctx, args...)
	return s, e == nil
}

// ask is a probe that also says why it has no answer.
func ask(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	if args[0] == "tailscale" {
		cmd = node.Tailscale(ctx, args[1:]...)
	}
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	cmd.WaitDelay = time.Second
	b, e := cmd.Output()
	if e != nil && ctx.Err() != nil && !errors.Is(e, exec.ErrNotFound) {
		e = ctx.Err()
	}
	return strings.TrimSpace(string(b)), e
}
func num(s string) int64       { i, _ := strconv.ParseInt(s, 10, 64); return i }
func decimal(s string) float64 { v, _ := strconv.ParseFloat(s, 64); return v }
func disk(home string) (int64, int64) {
	var s syscall.Statfs_t
	if syscall.Statfs(home, &s) != nil {
		return 0, 0
	}
	return int64(s.Blocks) * int64(s.Bsize), int64(s.Bavail) * int64(s.Bsize)
}
func roomy(path string) bool {
	total, free := disk(path)
	return total > 0 && free > min(total/10, 20e9)
}
func sameDisk(a, b string) bool {
	x, e := os.Stat(a)
	y, e2 := os.Stat(b)
	if e != nil || e2 != nil {
		return true
	}
	s, ok := x.Sys().(*syscall.Stat_t)
	t, ok2 := y.Sys().(*syscall.Stat_t)
	return ok && ok2 && s.Dev == t.Dev
}

var programName = regexp.MustCompile(`^[a-zA-Z0-9._+-]{1,40}$`)

func Label(n *node.Node, command string) string { return labeler(n)(command) }
func labeler(n *node.Node) func(string) string {
	patterns := n.Me().Labels
	names := slices.Sorted(maps.Keys(patterns))
	re := map[string]*regexp.Regexp{}
	for _, k := range names {
		re[k], _ = regexp.Compile(patterns[k])
	}
	return func(command string) string {
		for _, k := range names {
			if r := re[k]; r != nil && r.MatchString(command) {
				return k
			}
		}
		// macOS app paths often contain spaces, including helper executables.
		if app, _, ok := strings.Cut(command, ".app/Contents/"); ok && filepath.IsAbs(app) && !strings.ContainsAny(filepath.Dir(app), " \t") {
			name := filepath.Base(app)
			if strings.HasPrefix(name, "T3 Code") {
				return "T3 Code"
			}
			if name == "OrbStack" {
				return "Docker"
			}
			if len(name) <= 60 && !strings.ContainsAny(name, "\r\n") {
				return name
			}
		}
		args := strings.Fields(command)
		if len(args) == 0 {
			return "Other"
		}
		name := filepath.Base(args[0])
		switch strings.ToLower(name) {
		case "docker", "dockerd", "containerd", "com.docker.backend", "containerd-shim-runc-v2":
			return "Docker"
		case "codex", "claude", "gemini", "t3":
			return "Agents"
		}
		if !programName.MatchString(name) {
			return "Other"
		}
		return name
	}
}
func programs(ctx context.Context, n *node.Node) []Program {
	raw, _ := probe(ctx, "ps", "-axo", "rss=,pcpu=,command=")
	by := map[string]Program{}
	label := labeler(n)
	for l := range strings.Lines(raw) {
		a := strings.Fields(l)
		if len(a) < 3 {
			continue
		}
		name := label(strings.Join(a[2:], " "))
		p := by[name]
		p.Name = name
		p.Memory += num(a[0]) * 1024
		p.Busy += decimal(a[1]) / 100
		by[name] = p
	}
	ps := slices.Collect(maps.Values(by))
	slices.SortFunc(ps, func(a, b Program) int { return cmp.Compare(b.Memory, a.Memory) })
	return ps[:min(len(ps), 16)]
}

var versionRE = regexp.MustCompile(`[0-9]+(\.[0-9]+)+([-+][a-zA-Z0-9.-]+)?`)

// x86sim finds the newest iOS that x86Sim has on Linux.
func x86sim(home string) (version string) {
	all, _ := filepath.Glob(filepath.Join(home, ".local/share/x86sim/runtimes/ios-*/RuntimeRoot"))
	for _, p := range all {
		v, _, _ := strings.Cut(strings.TrimPrefix(filepath.Base(filepath.Dir(p)), "ios-"), "-") // ios-27.3-24C64-arm64
		version = max(version, v)
	}
	return version
}

// simctl lists empty runtimes too. A watch or TV device does not qualify for iOS work.
func iosRuntime(devices string) string {
	var version string
	for line := range strings.Lines(devices) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "--") {
			version = ""
			if strings.HasPrefix(line, "-- iOS ") {
				version = versionRE.FindString(line)
			}
		} else if version != "" && strings.Contains(line, "(") {
			return version
		}
	}
	return ""
}

func dockerTool(ctx context.Context, n *node.Node) Tool {
	s, e := docker.Output(ctx, n, "version", "--format", "{{.Server.Version}}")
	if e != nil {
		return Tool{Why: "Install Docker and start its engine"}
	}
	if _, e := docker.Output(ctx, n, "compose", "version"); e != nil {
		return Tool{Why: "Install the Compose plugin of Docker"}
	}
	return Tool{OK: true, Version: versionRE.FindString(s)}
}

// tools is not sure when one did not answer. A busy machine is slow, but it still has what it had.
func tools(ctx context.Context, n *node.Node, last map[string]Tool) (out map[string]Tool, sure bool) {
	out, sure = map[string]Tool{}, true
	silent := func(k string) {
		sure = false
		if out[k] = last[k]; !out[k].OK {
			out[k] = Tool{Why: "It did not answer. LYNK asks again in a minute"}
		}
	}
	late := func(e error) bool { return errors.Is(e, context.DeadlineExceeded) || errors.Is(e, context.Canceled) }
	check := func(k, why string, args ...string) {
		s, e := ask(ctx, args...)
		if late(e) {
			silent(k)
			return
		}
		if e == nil {
			why = ""
		}
		out[k] = Tool{e == nil, versionRE.FindString(s), why}
	}
	for _, k := range []string{"git", "gh", "tailscale", "codex", "claude", "gemini", "node", "go", "pnpm", "uv", "bun"} {
		if k == "git" && !gitAvailable(ctx) {
			out[k] = Tool{Why: "Install Git or the Xcode command line tools"}
			continue
		}
		arg := "--version"
		if k == "go" || k == "tailscale" {
			arg = "version"
		}
		check(k, "Install "+k+" and put it on PATH", k, arg)
	}
	if runtime.GOOS == "darwin" {
		check("xcode", "Install Xcode and open it once", "xcodebuild", "-version")
		devices, e := ask(ctx, "xcrun", "simctl", "list", "devices", "available")
		if v := iosRuntime(devices); e == nil && v != "" {
			out["simulators"] = Tool{OK: true, Version: v}
		} else if late(e) || e != nil && out["xcode"].OK { // with Xcode there, it can fail while the Mac is busy
			silent("simulators")
		} else {
			out["simulators"] = Tool{Why: "Install an iOS runtime and create a device in Xcode"}
		}
	} else {
		out["xcode"] = Tool{Why: "Use a Mac with Xcode"}
		out["simulators"] = Tool{Why: "Use a Mac with Xcode, or install x86Sim and a version of iOS"}
		if v := x86sim(n.Home); v != "" {
			out["simulators"] = Tool{OK: true, Version: v}
		}
	}
	adb := "adb"
	for _, dir := range []string{os.Getenv("ANDROID_HOME"), os.Getenv("ANDROID_SDK_ROOT"), filepath.Join(n.Home, "Android/Sdk"), filepath.Join(n.Home, "Library/Android/sdk")} {
		if dir != "" {
			p := filepath.Join(dir, "platform-tools/adb")
			if _, e := os.Stat(p); e == nil {
				adb = p
				break
			}
		}
	}
	check("android", "Install Android SDK platform tools", adb, "version")
	out["docker"] = dockerTool(ctx, n)
	return out, sure
}

type sampler struct {
	total, idle int64
	slow        time.Time
	f           Facts
}

func (s *sampler) sample(ctx context.Context, n *node.Node) Facts {
	f := s.f
	f.OS = runtime.GOOS
	f.Arch = runtime.GOARCH
	f.Cores = runtime.NumCPU()
	f.Disk, f.DiskFree = disk(n.Home)
	slow := time.Since(s.slow) > 5*time.Minute
	s.system(ctx, &f, slow)
	if slow {
		var sure bool
		f.Tools, sure = tools(ctx, n, f.Tools)
		f.T3, _ = t3.Look(ctx, n)
		if s.slow = time.Now(); !sure {
			s.slow = s.slow.Add(-4 * time.Minute)
		}
	}
	f.Programs = programs(ctx, n)
	f.Threads, _ = t3.Threads(ctx, n)
	f.Groups = groups(n.Me(), f)
	f.Checks = map[string]Check{}
	for k, h := range n.Me().Checks {
		if !filepath.IsLocal(k) {
			continue
		}
		c := Check{Text: "no recent backup mark"}
		if i, e := os.Stat(n.State("marks", k)); e == nil {
			c.Last = i.ModTime()
			c.OK = time.Since(c.Last) < time.Duration(h)*time.Hour
			if c.OK {
				c.Text = ""
			}
		}
		f.Checks[k] = c
	}
	s.f = f
	return f
}

func gitAvailable(ctx context.Context) bool {
	path, e := exec.LookPath("git")
	if e != nil {
		return false
	}
	if runtime.GOOS == "darwin" && path == "/usr/bin/git" {
		if _, ok := probe(ctx, "xcode-select", "-p"); !ok {
			return false
		}
	}
	_, ok := probe(ctx, "git", "--version")
	return ok
}

func macLogin(ctx context.Context) task {
	return task{"automatic login", "User services start only after login. FileVault requires someone to unlock the Mac after a restart.", "Open System Settings → Users & Groups → Automatically log in as. With FileVault on, plan to log in by hand after each restart.", func() bool {
		u, ok := probe(ctx, "defaults", "read", "/Library/Preferences/com.apple.loginwindow", "autoLoginUser")
		if !ok || u == "" || u != os.Getenv("USER") {
			return false
		}
		// A saved login preference cannot unlock a FileVault disk.
		status, ok := probe(ctx, "fdesetup", "status")
		return ok && strings.HasPrefix(status, "FileVault is Off")
	}, false, ""}
}

// Space returns total bytes and bytes available to the caller.
func Space(path string) (total, free int64) { return disk(path) }

// Reserved returns free bytes reserved for privileged users.
func Reserved(path string) int64 { return reserved(path) }

// OtherDisks lists local mounts separate from home.
func OtherDisks(home string) []string { return otherDisks(home) }

// SameDisk also returns true when either path cannot be checked.
func SameDisk(a, b string) bool { return sameDisk(a, b) }
