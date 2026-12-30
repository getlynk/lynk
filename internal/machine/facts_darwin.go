package machine

import (
	"context"
	"github.com/getlynk/lynk/internal/node"
	"regexp"
	"strings"
	"time"
)

var freePercent = regexp.MustCompile(`System-wide memory free percentage:\s*([0-9]+)%`)

// Inactive pages can include anonymous memory that would have to be swapped.
// Use the system's pressure estimate, and avoid adding work during a warning.
func availableMemory(total int64, pressure, level string) int64 {
	if level == "2" || level == "4" {
		return 0
	}
	m := freePercent.FindStringSubmatch(pressure)
	if len(m) != 2 || num(m[1]) > 100 {
		return 0
	}
	return total * num(m[1]) / 100
}

func (s *sampler) system(ctx context.Context, f *Facts, slow bool) {
	if slow {
		v, _ := probe(ctx, "sw_vers", "-productVersion")
		f.System = "macOS " + v
		if f.Model == "" { // "MacBook Air" says more than "Mac16,13"
			v, _ = probe(ctx, "system_profiler", "SPHardwareDataType")
			if m := regexp.MustCompile(`Model Name: (.+)`).FindStringSubmatch(v); m != nil {
				f.Model = strings.TrimSpace(m[1])
			} else {
				f.Model, _ = probe(ctx, "sysctl", "-n", "hw.model")
			}
		}
		f.Processor, _ = probe(ctx, "sysctl", "-n", "machdep.cpu.brand_string")
		v, _ = probe(ctx, "sysctl", "-n", "hw.memsize")
		f.Memory = num(v)
		v, _ = probe(ctx, "sysctl", "-n", "kern.boottime")
		f.Since = time.Unix(num(regexp.MustCompile(`[0-9]+`).FindString(v)), 0)
		v, _ = probe(ctx, "pmset", "-g", "batt")
		f.Battery = strings.Contains(v, "InternalBattery")
		f.Unplugged = f.Battery && strings.Contains(v, "'Battery Power'")
		v, _ = probe(ctx, "pmset", "-g")
		f.Awake = regexp.MustCompile(`(?m)^\s*(sleep\s+0|SleepDisabled\s+1)\b`).MatchString(v)
	}
	if f.Battery {
		v, _ := probe(ctx, "ioreg", "-r", "-k", "AppleClamshellState", "-d", "1")
		f.LidClosed = strings.Contains(v, `"AppleClamshellState" = Yes`)
	}
	pressure, _ := probe(ctx, "memory_pressure", "-Q")
	level, _ := probe(ctx, "sysctl", "-n", "kern.memorystatus_vm_pressure_level")
	f.MemFree = availableMemory(f.Memory, pressure, level)
	// An overloaded Mac does not finish top in time. What it said until then is the average since the Mac was turned on.
	top, ok := probe(ctx, "top", "-l", "2", "-s", "1", "-n", "0", "-stats", "pid")
	f.Busy = 1
	for l := range strings.Lines(top) {
		if ok && strings.HasPrefix(l, "CPU usage:") {
			a := strings.Fields(l)
			if len(a) >= 8 {
				f.Busy = 1 - decimal(strings.TrimSuffix(a[6], "%"))/100
			}
		}
	}
}

func dockerInServices(context.Context, *node.Node) bool { return false }

func reserved(string) int64 { return 0 }

// otherDisks: on a Mac an extra volume is mostly a backup disk, which is meant to fill up, or an installer.
// Users opt in explicitly with `lynk disk set NAME --mount PATH`.
func otherDisks(string) []string { return nil }
