package site

import (
	"golang.org/x/sys/unix"
	"strings"
	"syscall"
)

func bootID() string { id, _ := unix.Sysctl("kern.bootsessionuuid"); return id }
func isMount(path string) bool {
	var fs syscall.Statfs_t
	if syscall.Statfs(path, &fs) != nil {
		return false
	}
	var b strings.Builder
	for _, c := range fs.Mntonname {
		if c == 0 {
			break
		}
		b.WriteByte(byte(c))
	}
	return b.String() == path
}

func changeTime(s *syscall.Stat_t) int64 { return s.Ctimespec.Nano() }

func flushTree(dir string) error {
	if err := syscall.Sync(); err != nil {
		return err
	}
	return syncDir(dir)
}
