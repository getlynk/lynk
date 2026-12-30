package disk

import (
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func statCtime(st os.FileInfo) time.Time {
	s := st.Sys().(*syscall.Stat_t).Ctimespec
	return time.Unix(s.Sec, s.Nsec)
}
func ioBusy() bool { return false }
func mounts() []mount {
	count, e := syscall.Getfsstat(nil, unix.MNT_NOWAIT)
	if e != nil {
		return nil
	}
	buf := make([]syscall.Statfs_t, count)
	count, e = syscall.Getfsstat(buf, unix.MNT_NOWAIT)
	if e != nil {
		return nil
	}
	str := func(v []int8) string {
		var b []byte
		for _, x := range v {
			if x == 0 {
				break
			}
			b = append(b, byte(x))
		}
		return string(b)
	}
	var out []mount
	for _, s := range buf[:min(count, len(buf))] {
		kind := str(s.Fstypename[:])
		if s.Flags&unix.MNT_LOCAL == 0 {
			kind = ""
		}
		out = append(out, mount{path: str(s.Mntonname[:]), kind: kind})
	}
	return out
}
func power(ctx context.Context) (bool, int) {
	s, ok := probe(ctx, "pmset", "-g", "batt")
	if !ok {
		return false, 0
	}
	pct, _ := strconv.Atoi(strings.TrimSuffix(regexp.MustCompile("[0-9]+%").FindString(s), "%"))
	return strings.Contains(s, "AC Power"), pct
}

// Read only scalar values in their enclosing dictionary. Never resolve a DTD.
func apfs(raw string, device string) (int64, int64) {
	dec := xml.NewDecoder(strings.NewReader(raw))
	type dict struct {
		size, free int64
		match      bool
	}
	var stack []dict
	var k string
	for {
		t, e := dec.Token()
		if e != nil {
			return 0, 0
		}
		switch x := t.(type) {
		case xml.StartElement:
			switch x.Name.Local {
			case "dict":
				stack = append(stack, dict{})
			case "key", "integer", "string":
				if len(stack) == 0 {
					return 0, 0
				}
				var s string
				if dec.DecodeElement(&s, &x) != nil {
					return 0, 0
				}
				if x.Name.Local == "key" {
					k = s
					continue
				}
				v := &stack[len(stack)-1]
				switch k {
				case "CapacityCeiling":
					v.size, _ = strconv.ParseInt(s, 10, 64)
				case "CapacityFree":
					v.free, _ = strconv.ParseInt(s, 10, 64)
				case "DeviceIdentifier":
					v.match = v.match || s == device
				}
				k = ""
			}
		case xml.EndElement:
			if x.Name.Local == "dict" && len(stack) > 0 {
				v := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if v.match && v.size > 0 && v.free >= 0 && v.free <= v.size {
					return v.size, v.free
				}
				if v.match && len(stack) > 0 {
					stack[len(stack)-1].match = true
				}
			}
		}
	}
}
func extra(ctx context.Context, d *DiskInfo, dev uint64, cats map[string]*Category) {
	var st syscall.Statfs_t
	if syscall.Statfs(d.Mount, &st) == nil {
		var b []byte
		for _, x := range st.Mntfromname {
			if x == 0 {
				break
			}
			b = append(b, byte(x))
		}
		if s, ok := probe(ctx, "diskutil", "apfs", "list", "-plist"); ok {
			total, free := apfs(s, strings.TrimPrefix(string(b), "/dev/"))
			if total > 0 {
				d.Total = total
				d.Free = free
				d.Used = total - free
				d.Reserved = 0
			}
		}
	}
	if d.Mount == "/" || d.Mount == "/System/Volumes/Data" || strings.HasPrefix(d.Mount, "/Users/") {
		if s, ok := probe(ctx, "tmutil", "listlocalsnapshots", "/"); ok {
			d.Snapshots = regexp.MustCompile("[0-9]{4}-[0-9]{2}-[0-9]{2}-[0-9]{6}").FindAllString(s, -1)
		}
	}
	if c := cats["docker"]; c != nil && c.Apparent > c.Bytes {
		d.Notes = append(d.Notes, fmt.Sprintf("Docker disk image sparse gap %.1f GB", float64(c.Apparent-c.Bytes)/gb))
	}
	s, ok := probe(ctx, "lsof", "-nP", "+L1", "-FDis")
	if !ok {
		d.Partial = true
		return
	}
	c := &Category{Name: "deleted-but-open"}
	seen := counter{}
	var id inode
	var size int64
	flush := func() {
		if id.dev == dev && id.ino != 0 && !seen[id] {
			seen[id] = true
			c.Bytes += size
		}
	}
	for line := range strings.Lines(s) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		switch line[0] {
		case 'D':
			flush()
			id = inode{}
			size = 0
			id.dev, _ = strconv.ParseUint(line[1:], 0, 64)
		case 'i':
			id.ino, _ = strconv.ParseUint(line[1:], 10, 64)
		case 's':
			size, _ = strconv.ParseInt(line[1:], 10, 64)
		}
	}
	flush()
	if c.Bytes > 0 {
		cats[c.Name] = c
	}
	d.Notes = append(d.Notes, "Deleted open files cover own processes only")
}
