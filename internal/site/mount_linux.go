package site

import (
	"golang.org/x/sys/unix"
	"os"
	"strings"
	"syscall"
)

func bootID() string { return strings.TrimSpace(string(fileBytes("/proc/sys/kernel/random/boot_id"))) }
func isMount(path string) bool {
	b, _ := os.ReadFile("/proc/self/mountinfo")
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for line := range strings.SplitSeq(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 4 && unescape.Replace(fields[4]) == path {
			return true
		}
	}
	return false
}

func changeTime(s *syscall.Stat_t) int64 { return s.Ctim.Nano() }

func flushTree(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return unix.Syncfs(int(f.Fd()))
}
