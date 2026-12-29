package project

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

func workingDirs(ctx context.Context) map[int]string {
	out := map[int]string{}
	pid := 0
	for line := range strings.SplitSeq(output(ctx, "lsof", "-nP", "-a", "-d", "cwd", "-u", strconv.Itoa(os.Getuid()), "-Fpn"), "\n") {
		if strings.HasPrefix(line, "p") {
			pid, _ = strconv.Atoi(line[1:])
		} else if strings.HasPrefix(line, "n") {
			out[pid] = line[1:]
		}
	}
	return out
}

// KERN_PROCARGS2 keeps argument boundaries and avoids scraping ps output.
func arguments(pid int, env bool) []string {
	mib := [3]int32{1, 49, int32(pid)}
	buf := make([]byte, 1<<20)
	size := uintptr(len(buf))
	_, _, errno := syscall.Syscall6(syscall.SYS___SYSCTL, uintptr(unsafe.Pointer(&mib[0])), 3, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, 0)
	if errno != 0 || size < 5 {
		return nil
	}
	argc := int(binary.LittleEndian.Uint32(buf))
	_, s, _ := strings.Cut(string(buf[4:size]), "\x00")
	parts := strings.Split(strings.TrimLeft(s, "\x00"), "\x00")
	if len(parts) < argc {
		return nil
	}
	if !env {
		return parts[:argc]
	}
	return parts[argc:]
}

func units(ctx context.Context, ps map[int]process) map[int]string {
	out := map[int]string{}
	for line := range strings.SplitSeq(output(ctx, "launchctl", "list"), "\n") {
		f := strings.Fields(line)
		if len(f) == 3 {
			if pid, e := strconv.Atoi(f[0]); e == nil {
				out[pid] = f[2]
			}
		}
	}
	return out
}

func listeners(ctx context.Context) map[int][]int {
	out := map[int][]int{}
	pid := 0
	for line := range strings.SplitSeq(output(ctx, "lsof", "-nP", "-a", "-u", strconv.Itoa(os.Getuid()), "-iTCP", "-sTCP:LISTEN", "-Fpn"), "\n") {
		if strings.HasPrefix(line, "p") {
			pid, _ = strconv.Atoi(line[1:])
		} else if strings.HasPrefix(line, "n") {
			port, e := strconv.Atoi(line[strings.LastIndex(line, ":")+1:])
			if e == nil {
				out[pid] = append(out[pid], port)
			}
		}
	}
	return out
}

func simulators(ctx context.Context) []instance {
	var data struct {
		Devices map[string][]struct{ Name, UDID string }
	}
	if json.Unmarshal([]byte(output(ctx, "xcrun", "simctl", "list", "devices", "booted", "-j")), &data) != nil {
		return nil
	}
	var out []instance
	for runtime, ds := range data.Devices {
		for _, d := range ds {
			out = append(out, instance{Server: Server{Name: d.Name, Kind: "simulator", Command: runtime}, ID: d.UDID})
		}
	}
	return out
}

func simulator(ctx context.Context, id, action string) error {
	if action == "stop" {
		action = "shutdown"
	} else {
		action = "boot"
	}
	if exec.CommandContext(ctx, "xcrun", "simctl", action, id).Run() != nil {
		return errAction
	}
	return nil
}
