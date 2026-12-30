package machine

import (
	"context"
	"github.com/getlynk/lynk/internal/node"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

func read(path string) string { b, _ := os.ReadFile(path); return strings.TrimSpace(string(b)) }
func (s *sampler) system(ctx context.Context, f *Facts, slow bool) {
	for l := range strings.Lines(read("/proc/meminfo")) {
		a := strings.Fields(l)
		if len(a) < 2 {
			continue
		}
		switch a[0] {
		case "MemTotal:":
			f.Memory = num(a[1]) * 1024
		case "MemAvailable:":
			f.MemFree = num(a[1]) * 1024
		}
	}
	raw := read("/proc/stat")
	line, _, _ := strings.Cut(raw, "\n")
	a := strings.Fields(line)
	if len(a) >= 9 {
		var total int64
		for _, v := range a[1:9] {
			total += num(v)
		}
		idle := num(a[4]) + num(a[5])
		if total > s.total {
			f.Busy = min(1, max(0, 1-float64(idle-s.idle)/float64(total-s.total)))
		}
		s.total, s.idle = total, idle
	}
	if !slow {
		return
	}
	for l := range strings.Lines(raw) {
		if v, ok := strings.CutPrefix(l, "btime "); ok {
			f.Since = time.Unix(num(strings.TrimSpace(v)), 0)
		}
	}
	for l := range strings.Lines(read("/etc/os-release")) {
		if v, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
			f.System = strings.Trim(strings.TrimSpace(v), "\"")
		}
	}
	f.Model = read("/sys/class/dmi/id/product_name")
	for l := range strings.Lines(read("/proc/cpuinfo")) {
		if k, v, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == "model name" {
			f.Processor = strings.TrimSpace(v)
			break
		}
	}
	paths, _ := filepath.Glob("/sys/class/power_supply/*/type")
	f.Battery, f.Unplugged = false, false
	for _, p := range paths {
		if read(p) == "Battery" {
			f.Battery = true
			f.Unplugged = f.Unplugged || read(filepath.Join(filepath.Dir(p), "status")) == "Discharging"
		}
	}
	state, _ := probe(ctx, "systemctl", "show", "sleep.target", "-p", "LoadState", "--value")
	f.Awake = state == "masked" || !f.Battery && os.Getenv("DISPLAY") == "" && read("/sys/power/state") == ""
	if !f.Awake {
		v, _ := probe(ctx, "systemd-analyze", "cat-config", "systemd/logind.conf")
		idle := "ignore"
		lid := "suspend"
		for l := range strings.Lines(v) {
			k, x, _ := strings.Cut(strings.TrimSpace(l), "=")
			switch k {
			case "IdleAction":
				idle = x
			case "HandleLidSwitch":
				lid = x
			}
		}
		f.Awake = idle == "ignore" && (!f.Battery || lid == "ignore")
	}
}

// dockerInServices asks as the daemon would. After a person was added to the group docker, the services have access before
// the terminal has.
func dockerInServices(ctx context.Context, n *node.Node) bool {
	if n.Me().Docker != "" {
		return false
	}
	_, ok := probe(ctx, "systemd-run", "--user", "--wait", "--pipe", "--quiet", "--collect", "docker", "compose", "ls", "-q")
	return ok
}

// otherDisks are the mounted disks beside the one with the home folder. Network drives can hang, so they are left out.
func otherDisks(home string) []string {
	b, _ := os.ReadFile("/proc/self/mounts")
	return mountedDisks(string(b), home)
}
func mountedDisks(table, home string) []string {
	seen := map[string]bool{}
	var out []string
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\134`, `\`)
	for l := range strings.Lines(table) {
		f := strings.Fields(l)
		if len(f) < 4 || !strings.HasPrefix(f[0], "/dev/") && f[2] != "zfs" || strings.HasPrefix(f[0], "/dev/loop") || seen[f[0]] || slices.Contains(strings.Split(f[3], ","), "ro") {
			continue
		}
		seen[f[0]] = true
		if at := unescape.Replace(f[1]); !sameDisk(at, home) {
			out = append(out, at)
		}
	}
	return out
}

func reserved(path string) int64 {
	var s syscall.Statfs_t
	if syscall.Statfs(path, &s) != nil {
		return 0
	}
	return max(0, (int64(s.Bfree)-int64(s.Bavail))*int64(s.Bsize))
}
