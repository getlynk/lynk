package project

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

func workingDirs(ctx context.Context) map[int]string {
	out := map[int]string{}
	files, _ := os.ReadDir("/proc")
	for _, f := range files {
		pid, e := strconv.Atoi(f.Name())
		if e != nil {
			continue
		}
		if dir, e := os.Readlink("/proc/" + f.Name() + "/cwd"); e == nil {
			out[pid] = dir
		}
	}
	return out
}

func arguments(pid int, env bool) []string {
	file := "cmdline"
	if env {
		file = "environ"
	}
	b, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/" + file)
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
}

func units(ctx context.Context, ps map[int]process) map[int]string {
	out := map[int]string{}
	for pid := range ps {
		b, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cgroup")
		last := filepath.Base(strings.TrimSpace(string(b)))
		if strings.HasSuffix(last, ".service") {
			out[pid] = last
		}
	}
	return out
}

func listeners(ctx context.Context) map[int][]int {
	out := map[int][]int{}
	re := regexp.MustCompile(`pid=(\d+)`)
	for line := range strings.SplitSeq(output(ctx, "ss", "-ltnpH"), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		port, _ := strconv.Atoi(f[3][strings.LastIndex(f[3], ":")+1:])
		for _, m := range re.FindAllStringSubmatch(line, -1) {
			pid, _ := strconv.Atoi(m[1])
			out[pid] = append(out[pid], port)
		}
	}
	return out
}

func simulators(ctx context.Context) []instance              { return nil }
func simulator(ctx context.Context, id, action string) error { return errAction }
