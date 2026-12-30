package disk

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func statCtime(st os.FileInfo) time.Time {
	s := st.Sys().(*syscall.Stat_t).Ctim
	return time.Unix(s.Sec, s.Nsec)
}
func read(p string) string { b, _ := os.ReadFile(p); return strings.TrimSpace(string(b)) }
func mounts() []mount {
	var out []mount
	unescape := strings.NewReplacer("\\040", " ", "\\011", "\t", "\\134", "\\")
	for line := range strings.Lines(read("/proc/self/mounts")) {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		m := mount{path: unescape.Replace(f[1]), kind: f[2]}
		if strings.HasPrefix(f[0], "/dev/") {
			src := f[0]
			if resolved, e := filepath.EvalSymlinks(src); e == nil {
				src = resolved
			}
			dev := filepath.Base(src)
			dir, e := filepath.EvalSymlinks("/sys/class/block/" + dev)
			if e == nil {
				if read(dir+"/partition") != "" {
					dev = filepath.Base(filepath.Dir(dir))
				}
			}
			m.slow = read("/sys/block/"+dev+"/queue/rotational") == "1"
		}
		out = append(out, m)
	}
	return out
}
func ioBusy() bool {
	for line := range strings.Lines(read("/proc/pressure/io")) {
		if strings.HasPrefix(line, "full ") {
			for _, f := range strings.Fields(line) {
				if v, ok := strings.CutPrefix(f, "avg60="); ok {
					x, _ := strconv.ParseFloat(v, 64)
					return x > 15
				}
			}
		}
	}
	return false
}
func extra(ctx context.Context, d *DiskInfo, dev uint64, cats map[string]*Category) {
	c := &Category{Name: "deleted-but-open"}
	seen := counter{}
	fds, _ := filepath.Glob("/proc/[0-9]*/fd/*")
	for _, p := range fds {
		if ctx.Err() != nil {
			d.Partial = true
			break
		}
		link, e := os.Readlink(p)
		if e != nil || !strings.HasSuffix(link, " (deleted)") {
			continue
		}
		st, e := os.Stat(p)
		if e != nil || key(st).dev != dev || !st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Nlink != 0 || seen[key(st)] {
			continue
		}
		seen[key(st)] = true
		c.Bytes += blocks(st)
	}
	if c.Bytes > 0 {
		cats[c.Name] = c
	}
}
func power(context.Context) (bool, int) {
	paths, _ := filepath.Glob("/sys/class/power_supply/*/type")
	for _, p := range paths {
		dir := filepath.Dir(p)
		if read(dir+"/scope") == "Device" {
			continue
		}
		if read(p) == "Battery" && read(dir+"/status") == "Discharging" {
			pct, _ := strconv.Atoi(read(dir + "/capacity"))
			return false, pct
		}
	}
	return true, 100
}
