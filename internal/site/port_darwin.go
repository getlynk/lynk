package site

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type darwinProc struct {
	pid  int
	name string
}

func inspectPort(ctx context.Context, port int) (portOwner, bool) {
	out, err := exec.CommandContext(ctx, "lsof", "-nP", "-a", "-u", strconv.Itoa(os.Getuid()), "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-Fp").Output()
	if err != nil {
		return portOwner{}, false
	}
	var pids []int
	for line := range strings.SplitSeq(string(out), "\n") {
		if rest, ok := strings.CutPrefix(line, "p"); ok {
			if pid, e := strconv.Atoi(strings.TrimSpace(rest)); e == nil {
				pids = append(pids, pid)
			}
		}
	}
	if len(pids) == 0 {
		return portOwner{}, false
	}
	labels := launchLabels(ctx)
	best := portOwner{}
	found := false
	for _, pid := range pids {
		owner := classifyDarwin(labels, darwinAncestors(ctx, pid))
		owner.PID = pid
		if !found || owner.Ephemeral && !best.Ephemeral || owner.Session && !best.Session {
			best = owner
			found = true
		}
	}
	return best, found
}

func launchLabels(ctx context.Context) map[int]string {
	out := map[int]string{}
	b, err := exec.CommandContext(ctx, "launchctl", "list").Output()
	if err != nil {
		return out
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) == 3 {
			if pid, e := strconv.Atoi(f[0]); e == nil && pid > 0 {
				out[pid] = f[2]
			}
		}
	}
	return out
}

func darwinAncestors(ctx context.Context, pid int) []darwinProc {
	var chain []darwinProc
	for range 16 {
		if pid <= 1 {
			break
		}
		b, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "ppid=,comm=").Output()
		if err != nil {
			break
		}
		f := strings.Fields(strings.TrimSpace(string(b)))
		if len(f) < 2 {
			break
		}
		ppid, err := strconv.Atoi(f[0])
		if err != nil {
			break
		}
		chain = append(chain, darwinProc{pid: pid, name: filepath.Base(strings.Join(f[1:], " "))})
		pid = ppid
	}
	return chain
}

func classifyDarwin(labels map[int]string, chain []darwinProc) portOwner {
	for _, p := range chain {
		if label := labels[p.pid]; label != "" {
			return portOwner{Unit: label}
		}
	}
	for _, p := range chain {
		if slices.Contains([]string{"claude", "codex", "agy", "opencode", "t3"}, p.name) {
			return portOwner{Unit: p.name, Ephemeral: true, Session: true}
		}
	}
	return portOwner{Session: true}
}
