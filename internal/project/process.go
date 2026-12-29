package project

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type process struct {
	parent, group int
	name          string
	memory        int64
	since         time.Time
}

func output(ctx context.Context, name string, args ...string) string {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	b, _ := cmd.Output() // some commands fail and still give a whole answer
	if ctx.Err() != nil {
		return "" // it may have been stopped halfway
	}
	return string(b)
}

func processes(ctx context.Context) map[int]process {
	out := map[int]process{}
	for line := range strings.SplitSeq(output(ctx, "ps", "-axo", "pid=,ppid=,uid=,rss=,lstart=,pgid=,stat=,comm="), "\n") {
		f := strings.Fields(line)
		if len(f) < 12 || strings.HasPrefix(f[10], "Z") || f[2] != strconv.Itoa(os.Getuid()) {
			continue
		}
		pid, _ := strconv.Atoi(f[0])
		ppid, _ := strconv.Atoi(f[1])
		rss, _ := strconv.ParseInt(f[3], 10, 64)
		at, e := time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(f[4:9], " "), time.Local)
		if e != nil {
			continue
		}
		group, _ := strconv.Atoi(f[9])
		out[pid] = process{ppid, group, filepath.Base(strings.Join(f[11:], " ")), rss * 1024, at}
	}
	return out
}

func within(root, dir string) bool { return dir == root || strings.HasPrefix(dir, root+"/") }
func ignored(name string) bool {
	return slices.Contains([]string{"", "sh", "zsh", "bash", "fish", "dash", "login", "tmux", "screen", "git", "lsof", "ps", "sshd", "claude", "codex", "agy", "opencode", "t3", "lynk", "ssh", "adb", "cloudflared", "rootlesskit", "systemd"}, name)
}

var inUse = func(ctx context.Context, root string) bool {
	dirs := workingDirs(ctx)
	ps := processes(ctx)
	if len(dirs) == 0 || len(ps) == 0 {
		return true
	}
	for pid, dir := range dirs {
		if within(root, dir) && pid != os.Getpid() && pid != os.Getppid() && !ignored(ps[pid].name) {
			return true
		}
	}
	return false
}

func stalePrograms(ctx context.Context, root string, v book) map[string]bool {
	out := map[string]bool{}
	want := map[string]string{}
	for id, item := range v.Items {
		_, k, _ := strings.Cut(id, "\x00")
		if k != "" && item.Mode == "" {
			want[k] = value(string(item.Raw))
		}
	}
	if len(want) == 0 {
		return out
	}
	for pid, dir := range workingDirs(ctx) {
		if !within(root, dir) || pid == os.Getpid() {
			continue
		}
		for _, kv := range arguments(pid, true) {
			k, x, ok := strings.Cut(kv, "=")
			if expected, known := want[k]; ok && known && x != expected {
				out[k] = true
			}
		}
	}
	return out
}

// Follow package runners through their shell, stopping at an interactive
// shell, an agent or another job. Multiple listeners can share one launcher.
func launcher(pid int, ps map[int]process, dirs map[int]string) int {
	root := pid
	for range 16 {
		parent := ps[pid].parent
		x, ok := ps[parent]
		if !ok || parent <= 1 || x.group != ps[pid].group || dirs[parent] == "" || !within(dirs[parent], dirs[root]) || dirs[parent] == "/" || parent == os.Getpid() {
			break
		}
		pid = parent
		if slices.Contains([]string{"sh", "dash", "bash", "zsh", "fish"}, x.name) {
			continue
		}
		if ignored(x.name) || x.name == "systemd-run" || x.name == "launchd" || protectedName.MatchString(x.name) {
			break
		}
		switch strings.Fields(x.name)[0] {
		case "node", "npm", "npx", "pnpm", "bun", "yarn", "deno", "python", "python3", "uv", "ruby", "go", "cargo", "make", "nodemon", "tsx", "vite", "next", "java", "tsx-watch", "turbo", "concurrently":
			root = parent
		default:
			return root
		}
	}
	return root
}

func restartArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	if strings.TrimSpace(strings.Join(args[1:], "")) == "" {
		fields := strings.Fields(args[0])
		if len(fields) > 1 && slices.Contains([]string{"npm", "pnpm", "yarn", "bun", "npx"}, fields[0]) {
			return fields
		}
	}
	return args
}
