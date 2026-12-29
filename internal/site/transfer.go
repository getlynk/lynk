package site

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

type Progress struct {
	Action     string `json:"action"`
	Files      int    `json:"files"`
	TotalFiles int    `json:"total_files"`
	Bytes      int64  `json:"bytes"`
	TotalBytes int64  `json:"total_bytes"`
	Resumed    bool   `json:"resumed,omitempty"`
}
type meter struct {
	*job
	p    Progress
	last time.Time
}

func (j *job) measure(action string, s snapshot) *meter {
	m := &meter{job: j, p: Progress{Action: action}}
	for _, list := range s.Folders {
		for _, v := range list {
			m.p.TotalFiles++
			m.p.TotalBytes += v.Size
		}
	}
	m.update()
	return m
}
func (m *meter) update() {
	if time.Since(m.last) < time.Second {
		return
	}
	m.last = time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.told[m.name]
	p := m.p
	st.Progress = &p
	m.told[m.name] = st
	m.Tell("sites", m.told)
}
func (m *meter) Write(b []byte) (int, error) {
	m.p.Bytes += int64(len(b))
	m.update()
	return len(b), nil
}
func (m *meter) finish() {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.told[m.name]
	st.Progress = nil
	if st.State == "" {
		delete(m.told, m.name)
	} else {
		m.told[m.name] = st
	}
	m.Tell("sites", m.told)
}
func follow(c *cli.Ctx, on string, q request, body io.Reader) (response, error) {
	type result struct {
		ans response
		e   error
	}
	done := make(chan result, 1)
	go func() { ans, e := send(c, c.Node, on, q, body); done <- result{ans, e} }()
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for {
		select {
		case r := <-done:
			return r.ans, r.e
		case <-tick.C:
			target := on
			if q.Action == "backup" {
				var site Site
				if settings.Decode(q.Spec, &site) == nil && site.Backup != nil {
					target = site.Backup.To
				}
			}
			if q.Action == "move" && q.Dest != "" {
				target = q.Dest
			}
			ctx, cancel := context.WithTimeout(c, time.Second)
			ask := request{Name: q.Name, Action: "progress"}
			ans, e := send(ctx, c.Node, target, ask, nil)
			if q.Skip && target != on && ans.State.Progress == nil {
				ans, e = send(ctx, c.Node, on, ask, nil)
			}
			cancel()
			if e != nil {
				continue
			}
			if p := ans.State.Progress; p != nil {
				action := p.Action
				if p.Resumed {
					action += " (resuming)"
				}
				c.Note("%s  %d/%d files  %.2f/%.2f GB", action, p.Files, p.TotalFiles, float64(p.Bytes)/1e9, float64(p.TotalBytes)/1e9)
			} else if strings.HasPrefix(ans.State.Text, "Waiting") {
				c.Note("%s", ans.State.Text)
			}
		}
	}
}

// Send only requested records. Framing keeps the next file readable even
// when one record is truncated or has a broken tar header.
func sendParts(w http.ResponseWriter, r *http.Request, root string, s snapshot) error {
	k := r.URL.Query().Get("parts")
	list := s.Folders[k]
	var indices []int
	if err := json.NewDecoder(r.Body).Decode(&indices); err != nil {
		return err
	}
	for _, i := range indices {
		if i < 0 || i >= len(list) {
			return errors.New("bad file index")
		}
		if e := r.Context().Err(); e != nil {
			return e
		}
		f, e := os.Open(recordPath(filepath.Join(root, k), "", list[i].Path))
		if e != nil {
			if e = binary.Write(w, binary.BigEndian, int64(0)); e != nil {
				return e
			}
			continue
		}
		info, e := f.Stat()
		if e == nil && info.Size() > list[i].Size+(16<<20) {
			f.Close()
			if e = binary.Write(w, binary.BigEndian, int64(0)); e != nil {
				return e
			}
			continue
		}
		if e == nil {
			e = binary.Write(w, binary.BigEndian, info.Size())
		}
		if e == nil {
			_, e = io.CopyN(w, f, info.Size())
		}
		f.Close()
		if e != nil {
			return e
		}
	}
	return nil
}

func (j *job) fetchRecords(ctx context.Context, s Site, q request, from, path string) (io.ReadCloser, func(), error) {
	var snap snapshot
	if e := j.JSON(ctx, from, "GET", path+"&inventory=1", nil, &snap); e != nil {
		return nil, nil, e
	}
	if _, e := time.Parse(stamp, q.Copy); e != nil {
		return nil, nil, e
	}
	meter := j.measure("Recovering", snap)
	defer meter.finish()
	roots := map[string]string{}
	paths := j.folders(s, false)
	clean := func() {
		for _, dir := range roots {
			restore := keepDesktopTime(filepath.Dir(dir))
			os.RemoveAll(dir)
			restore()
		}
	}
	// Account for every folder sharing a disk before asking for any records.
	download := map[string]string{}
	required := map[uint64]int64{}
	disks := map[uint64]string{}
	for key, list := range snap.Folders {
		dest := paths[key]
		if key == "data" {
			dest = j.dir
		}
		st, e := os.Stat(dest)
		if e != nil {
			return nil, nil, e
		}
		dev := uint64(st.Sys().(*syscall.Stat_t).Dev)
		disks[dev] = dest
		// A helper can extract into a private database directory. The daemon
		// still needs to traverse the parent of its own download cache.
		cacheDev := dev
		if _, err := os.Stat(dest + "/."); os.IsPermission(err) {
			dest = j.dir
			info, e := os.Stat(dest)
			if e != nil {
				return nil, nil, e
			}
			cacheDev = uint64(info.Sys().(*syscall.Stat_t).Dev)
			disks[cacheDev] = dest
		}
		download[key] = dest
		var cache string
		_ = read(j.Data("downloads", j.name, q.Copy, key), &cache)
		for _, v := range list {
			required[dev] += v.Space + 8192
			if filepath.Dir(cache) != dest || !recordOK(ctx, cache, v, false) {
				required[cacheDev] += v.Space + 8192
			}
		}
	}
	for dev, need := range required {
		if e := availableSpace(disks[dev], need); e != nil {
			return nil, nil, fmt.Errorf("allow space for the download and extracted data at %s: %w", disks[dev], e)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(snap.Folders)) {
		list := snap.Folders[key]
		dest := download[key]
		dir, e := j.downloadDir(ctx, dest, key, q.Copy)
		if e != nil {
			return nil, nil, e
		}
		if st, e := os.Lstat(dir); e != nil || !st.IsDir() {
			return nil, nil, errors.New("invalid download folder")
		}
		roots[key] = dir
		var indices []int
		var need int64
		for i, v := range list {
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			if dest == paths[key] || key == "data" {
				need += v.Space + 8192
			}
			if recordOK(ctx, dir, v, true) {
				meter.p.Resumed = true
				j.resumed = true
				meter.p.Files++
				meter.p.Bytes += v.Size
				continue
			}
			if e := os.Remove(recordPath(dir, "", v.Path)); e != nil && !os.IsNotExist(e) {
				return nil, nil, e
			}
			indices = append(indices, i)
			need += v.Space + 8192
		}
		if e := availableSpace(dir, need); e != nil {
			return nil, nil, e
		}
		bad := map[string]bool{}
		if len(indices) > 0 {
			b, _ := json.Marshal(indices)
			res, e := j.Peer(ctx, from, "POST", path+"&parts="+url.QueryEscape(key), nil, bytes.NewReader(b))
			if e != nil {
				return nil, nil, e
			}
			e = func() error {
				defer res.Body.Close()
				for _, i := range indices {
					v := list[i]
					var size int64
					if e := binary.Read(res.Body, binary.BigEndian, &size); e != nil {
						return e
					}
					if size < 0 || size > v.Size+(16<<20) {
						return fmt.Errorf("damaged record %s/%s", key, v.Path)
					}
					target := recordPath(dir, "", v.Path)
					if e := os.MkdirAll(filepath.Dir(target), 0700); e != nil {
						return e
					}
					tmp, e := os.CreateTemp(filepath.Dir(target), ".incoming-")
					if e != nil {
						return e
					}
					h := sha256.New()
					before := meter.p.Bytes
					_, e = io.CopyN(io.MultiWriter(tmp, h, meter), res.Body, size)
					e = errors.Join(e, tmp.Close())
					if e != nil {
						os.Remove(tmp.Name())
						return e
					}
					if fmt.Sprintf("%x", h.Sum(nil)) != v.Hash {
						os.Remove(tmp.Name())
						bad[v.Path] = true
					} else if e = os.Rename(tmp.Name(), target); e != nil {
						return e
					}
					meter.p.Bytes = before + v.Size
					meter.p.Files++
					meter.update()
				}
				return nil
			}()
			if e != nil {
				return nil, nil, e
			}
		}
		damaged := snap.omitDamage(key, bad)
		if len(damaged) > 0 && !q.Skip {
			return nil, nil, fmt.Errorf("damaged records: %s. Use --skip-damaged for the rest", strings.Join(damaged, ", "))
		}
		snap.Skipped = append(snap.Skipped, damaged...)
	}
	return pipe(func(w io.Writer) error {
		if e := json.NewEncoder(w).Encode(snap); e != nil {
			return e
		}
		for _, k := range slices.Sorted(maps.Keys(snap.Folders)) {
			if e := writeRecords(w, roots[k], snap.Folders[k]); e != nil {
				return e
			}
		}
		return nil
	}), clean, nil
}

// Never adopt a folder supplied by the app as a transfer cache.
func (j *job) downloadDir(ctx context.Context, dest, key, id string) (string, error) {
	if !serviceName.MatchString(key) {
		return "", errors.New("invalid backup folder")
	}
	file := j.Data("downloads", j.name, id, key)
	var dir string
	if read(file, &dir) == nil && filepath.Dir(dir) == dest && strings.HasPrefix(filepath.Base(dir), ".lynk-before-") && exists(dir) {
		return dir, nil
	}
	if err := os.MkdirAll(dest, 0700); err != nil {
		return "", err
	}
	stampName := ".lynk-before-" + time.Now().UTC().Format(stamp)
	dir = filepath.Join(dest, stampName)
	defer keepDesktopTime(dest)()
	if err := os.Mkdir(dir, 0700); err != nil {
		if !os.IsPermission(err) {
			return "", err
		}
		if e := j.volume(ctx, dest, true, nil, nil, `mkdir -m 700 "$1"; if awk 'NR==1{exit !($1==0 && $2!=0)}' /proc/self/uid_map; then chown 0:0 "$1"; else chown "$2:$3" "$1"; fi`, "cache", stampName, fmt.Sprint(os.Getuid()), fmt.Sprint(os.Getgid())); e != nil {
			return "", e
		}
	}
	if e := j.remember(restoreRecord{Stage: stampName, Folders: []string{dest}, Step: "download"}); e != nil {
		return "", e
	}
	if e := node.WriteJSON(file, dir); e != nil {
		return "", e
	}
	return dir, nil
}
func operation(n *node.Node) (func(), error) { return machine.SiteOperation(n, false) }

type transferReader struct {
	ctx context.Context
	io.Reader
	j      *job
	action string
}

func (m *meter) advance(v entry) {
	if m == nil {
		return
	}
	m.p.Files++
	m.p.Bytes += v.Size
	m.update()
}
func (m *meter) track(r io.Reader, v entry, fn func(io.Reader) error) error {
	if m == nil {
		return fn(r)
	}
	before := m.p.Bytes
	err := fn(io.TeeReader(r, m))
	m.p.Bytes = before
	if err == nil {
		m.advance(v)
	}
	return err
}
