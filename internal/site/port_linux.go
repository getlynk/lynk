package site

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

func inspectPort(_ context.Context, port int) (portOwner, bool) {
	inodes := listeningInodes(port)
	if len(inodes) == 0 {
		return portOwner{}, false
	}
	pids := pidsForInodes(inodes)
	if len(pids) == 0 {
		return portOwner{}, false
	}
	selfCG := readCgroup(os.Getpid())
	best := portOwner{}
	found := false
	for _, pid := range pids {
		cg := readCgroup(pid)
		owner := classifyCgroup(cg, selfCG)
		owner.PID = pid
		if !owner.Ephemeral && owner.Unit == "" {
			if agent := agentAncestor(pid); agent != "" {
				owner.Unit = agent
				owner.Ephemeral = true
				owner.Session = true
			}
		}
		if !found || owner.Ephemeral && !best.Ephemeral || owner.Session && !best.Session {
			best = owner
			found = true
		}
	}
	return best, found
}

func listeningInodes(port int) map[string]bool {
	want := strings.ToUpper(strconv.FormatInt(int64(port), 16))
	for len(want) < 4 {
		want = "0" + want
	}
	out := map[string]bool{}
	for _, file := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for i, line := range strings.Split(string(b), "\n") {
			if i == 0 {
				continue
			}
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != "0A" {
				continue
			}
			_, hexPort, ok := strings.Cut(f[1], ":")
			if ok && strings.EqualFold(hexPort, want) && f[9] != "0" {
				out[f[9]] = true
			}
		}
	}
	return out
}

func pidsForInodes(inodes map[string]bool) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		fds, err := os.ReadDir(filepath.Join("/proc", entry.Name(), "fd"))
		if err != nil {
			continue
		}
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join("/proc", entry.Name(), "fd", fd.Name()))
			if err != nil {
				continue
			}
			if inode, ok := strings.CutPrefix(target, "socket:["); ok {
				inode = strings.TrimSuffix(inode, "]")
				if inodes[inode] {
					pids = append(pids, pid)
					break
				}
			}
		}
	}
	return pids
}

func readCgroup(pid int) string {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func cgroupPath(raw string) string {
	for line := range strings.SplitSeq(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if i := strings.LastIndexByte(line, ':'); i >= 0 {
			p := line[i+1:]
			if p != "" && p != "/" {
				return p
			}
		}
	}
	return ""
}

// classifyCgroup tells whether a Linux process lives in a persistent service, a container,
// a T3 Code agent scope (killed when the session ends), or an interactive session scope.
func classifyCgroup(cgroup, selfCgroup string) portOwner {
	cg := cgroupPath(cgroup)
	if cg == "" {
		return portOwner{}
	}
	unit := path.Base(cg)
	if strings.HasPrefix(unit, "docker-") || strings.HasPrefix(unit, "libpod-") || strings.HasPrefix(unit, "crio-") || strings.Contains(cg, "/docker") {
		return portOwner{Unit: unit}
	}
	if strings.HasPrefix(unit, "t3code-") || strings.Contains(cg, "/app-t3code-agents.slice/") {
		return portOwner{Unit: unit, Ephemeral: true, Session: true}
	}
	if strings.HasSuffix(unit, ".service") && !strings.HasPrefix(unit, "user@") {
		return portOwner{Unit: unit}
	}
	if strings.HasSuffix(unit, ".scope") {
		self := cgroupPath(selfCgroup)
		// A detached systemd-run scope outside the caller's own scope survives the caller's session.
		if strings.HasPrefix(unit, "run-") && cg != self {
			return portOwner{Unit: unit}
		}
		return portOwner{Unit: unit, Session: true}
	}
	return portOwner{}
}

func agentAncestor(pid int) string {
	for range 16 {
		if pid <= 1 {
			return ""
		}
		name, ppid, ok := procStat(pid)
		if !ok {
			return ""
		}
		if slices.Contains([]string{"claude", "codex", "agy", "opencode"}, name) {
			return name
		}
		pid = ppid
	}
	return ""
}

func procStat(pid int) (name string, ppid int, ok bool) {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", 0, false
	}
	s := string(b)
	open := strings.IndexByte(s, '(')
	close := strings.LastIndexByte(s, ')')
	if open < 0 || close <= open+1 || close+2 >= len(s) {
		return "", 0, false
	}
	fields := strings.Fields(s[close+2:])
	if len(fields) < 2 {
		return "", 0, false
	}
	ppid, err = strconv.Atoi(fields[1])
	if err != nil {
		return "", 0, false
	}
	return s[open+1 : close], ppid, true
}
