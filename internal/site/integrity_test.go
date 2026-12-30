package site

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// cutBackup leaves a backup that broke off right after the file last.
func cutBackup(t *testing.T, nw *network, j *job, s Site, last string) {
	t.Helper()
	store := nw.Node["one"].Data("site-backups", "demo")
	var prev snapshot
	previous := ""
	if ids := backups(store); len(ids) > 0 {
		previous = filepath.Join(store, ids[len(ids)-1])
		must(t, read(filepath.Join(previous, "manifest.json"), &prev))
		prev.ID = ids[len(ids)-1]
	}
	r, e := j.stream(t.Context(), s, prev, false)
	must(t, e)
	b, e := io.ReadAll(r)
	must(t, e)
	for cut := 512; cut < len(b); cut += 512 {
		dir := filepath.Join(store, ".resume-"+time.Now().UTC().Format(stamp))
		must(t, os.MkdirAll(dir, 0700))
		if _, e := receiveSnapshot(bytes.NewReader(b[:cut]), dir, previous, prev, false, false); e == nil {
			t.Fatal("not cut")
		}
		if got, ok := resumed(dir); ok {
			for _, list := range got.Folders {
				if list[len(list)-1].Path == last {
					return
				}
			}
		}
		must(t, os.RemoveAll(dir))
	}
	t.Fatal("no cut after " + last)
}

func TestRecoveryUndoKeepsNewFiles(t *testing.T) {
	slow(t)
	t.Parallel()
	testHelper(t)
	t.Run("restore", func(t *testing.T) {
		t.Parallel()
		nw := setup(t)
		host := t.TempDir()
		direct(t, host)
		write(t, filepath.Join(host, "old"), "old")
		j, s := stackFixture(t, nw, host)
		_, e := j.backup(t.Context(), s)
		must(t, e)
		r, e := j.Peer(t.Context(), "one", "GET", "/site/copy/demo", nil, nil)
		must(t, e)
		defer r.Body.Close()
		tmp, e := os.MkdirTemp(j.dir, ".restore-")
		must(t, e)
		must(t, j.receiveData(t.Context(), s, r.Body, tmp, false))
		j.unlock() // the daemon dies here and comes back
		m := nw.hosts["two"]
		m.cleanPartials()
		j = m.lock("demo")
		if e := j.deploy(t.Context(), request{Action: "start"}, &s, nil); e == nil {
			t.Fatal("start allowed during restore")
		}
		j.inspect(t.Context(), s)
		j.unlock()
		write(t, filepath.Join(host, "photo-of-today"), "new") // the app runs and people use it
		nw.call(true, "restore", "demo", "--undo")
		if len(findCopies(host, "photo-of-today")) == 0 {
			t.Fatal("LOST: the undo deleted a file written after the restore. No copy exists")
		}
	})
	t.Run("move", func(t *testing.T) {
		t.Parallel()
		nw := setup(t)
		src, dst := t.TempDir(), t.TempDir()
		direct(t, src, dst)
		write(t, filepath.Join(src, "photo"), "photo")
		j, s := stackFixture(t, nw, src)
		defer j.unlock()
		write(t, filepath.Join(j.version(1), "version.json"), "{}")
		j.tell()
		body, e := j.stream(t.Context(), s, snapshot{}, true)
		must(t, e)
		defer body.Close()
		dest := s
		dest.On, dest.Data, dest.Backup = "one", []Folder{{Host: dst, Inside: "/d0"}}, nil
		empty(t, nw.hosts["one"], dst)
		d := nw.hosts["one"].lock("demo")
		d.receiving = true
		must(t, d.receive(t.Context(), body, dest))
		saveFixture(t, nw.hosts["one"], dest) // the switch is saved: "one" has the site now
		d.unlock()                            // and dies before, or fails in, incoming.cleanup
		nw.hosts["one"].cleanPartials()
		write(t, filepath.Join(dst, "photo-of-today"), "new")
		d = nw.hosts["one"].lock("demo")
		d.inspect(t.Context(), dest)
		d.unlock()
		nw.call(false, "restore", "demo", "--undo")
		if len(findCopies(dst, "photo")) == 0 || len(findCopies(dst, "photo-of-today")) == 0 {
			left, _ := os.ReadDir(dst)
			t.Fatal("LOST: the undo emptied the live site on its new machine. Left:", left)
		}
	})
}

// A backup that reports success can be restored, whatever happened to the files or the connection meanwhile.
func TestBackupCanBeRestored(t *testing.T) {
	slow(t)
	t.Parallel()
	testHelper(t)
	check := func(name string, backup func(t *testing.T, nw *network, host string) (*job, Site)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			host := t.TempDir()
			direct(t, host, filepath.Join(host, "logs"))
			j, s := backup(t, setup(t), host)
			defer j.unlock()
			if e := j.restore(t.Context(), s, request{}); e != nil {
				t.Fatal("backup reported success and cannot be restored:", e)
			}
		})
	}
	again := func(t *testing.T, j *job, s Site) {
		t.Helper()
		_, e := j.backup(t.Context(), s)
		must(t, e)
	}
	check("hard link across a resume", func(t *testing.T, nw *network, host string) (*job, Site) {
		write(t, filepath.Join(host, "a"), "data")
		must(t, os.Link(filepath.Join(host, "a"), filepath.Join(host, "b")))
		j, s := stackFixture(t, nw, host)
		cutBackup(t, nw, j, s, "a")
		again(t, j, s)
		again(t, j, s) // the next night takes over the wrong record
		return j, s
	})
	check("links out of the folder and an attribute", func(t *testing.T, nw *network, host string) (*job, Site) {
		a, b, cache, logs := filepath.Join(host, "a"), filepath.Join(host, "b"), filepath.Join(host, "cache"), filepath.Join(host, "logs")
		for file, link := range map[string]string{a: filepath.Join(cache, "a"), b: filepath.Join(logs, "b")} {
			write(t, file, "data")
			must(t, os.Mkdir(filepath.Dir(link), 0700))
			must(t, os.Link(file, link))
		}
		label := func(v string) { must(t, unix.Setxattr(a, "user.label", []byte(v), 0)) }
		label("one")
		j, s := stackFixture(t, nw, host, logs)
		s.Backup.Exclude = []string{"cache"}
		again(t, j, s)
		label("two") // and nothing else
		again(t, j, s)
		must(t, os.RemoveAll(cache))
		label("three")
		t.Cleanup(func() {
			v := make([]byte, 10)
			if n, e := unix.Getxattr(a, "user.label", v); e != nil || string(v[:n]) != "two" {
				t.Errorf("the attribute was %q at the last backup and is %q: %v", "two", v[:max(n, 0)], e)
			}
		})
		return j, s
	})
	check("same size write during the backup", func(t *testing.T, nw *network, host string) (*job, Site) {
		log := filepath.Join(host, "sub", "log")
		write(t, log, "one")
		j, s := stackFixture(t, nw, host)
		body, e := j.stream(t.Context(), s, snapshot{}, false) // listed. Packing waits for the reader
		must(t, e)
		defer body.Close()
		must(t, os.WriteFile(log, []byte("two"), 0600))
		if res, e := j.Peer(t.Context(), "one", "PUT", "/site/copy/demo?keep=7", nil, body); e == nil {
			res.Body.Close()
		} else {
			again(t, j, s)
		}
		return j, s
	})
	// A big record is shorter on disk than was written, but its line in "done" arrived.
	check("power cut on the backup machine", func(t *testing.T, nw *network, host string) (*job, Site) {
		name := ""
		for i := 0; name == ""; i++ { // a record that is not among today's thirtieth
			n := fmt.Sprintf("a%d", i)
			if h := sha256.Sum256([]byte(n)); int64(h[0]%30) != time.Now().Unix()/86400%30 {
				name = n
			}
		}
		write(t, filepath.Join(host, name), strings.Repeat("photo", 100000))
		write(t, filepath.Join(host, "z"), "z")
		j, s := stackFixture(t, nw, host)
		cutBackup(t, nw, j, s, name)
		part, _ := filepath.Glob(filepath.Join(backupStore(nw, "one"), ".resume-*"))
		must(t, os.Truncate(recordPath(filepath.Join(part[0], "host0"), "", name), 128<<10)) // what ext4 had written by then
		again(t, j, s)
		return j, s
	})
}

// Ctrl-C while the swap moves files.
func TestRecoveryCancelDuringSwap(t *testing.T) {
	slow(t)
	t.Parallel()
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	logs := filepath.Join(host, "sub", "logs")
	direct(t, host, logs)
	write(t, filepath.Join(logs, "x"), "backup")
	const n = 100
	fill := func(text string) {
		for i := range n {
			must(t, os.WriteFile(filepath.Join(host, fmt.Sprintf("f%05d", i)), []byte(text), 0600))
		}
	}
	fill("backup")
	j, s := stackFixture(t, nw, host, logs)
	_, e := j.backup(t.Context(), s)
	must(t, e)
	fill("current")
	j.unlock()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { // as soon as the swap has moved something
		for ctx.Err() == nil {
			if d, _ := filepath.Glob(filepath.Join(host, ".lynk-before-*", "old", "f*")); len(d) > 0 {
				cancel()
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	var b bytes.Buffer
	code := nw.main(ctx, strings.NewReader(""), &b, &b, "restore", "demo")
	t.Log("lynk site restore: exit", code, b.String())
	for j = nil; j == nil; time.Sleep(20 * time.Millisecond) { // until the machine has finished with it
		j = nw.hosts["two"].lock("demo")
	}
	defer j.unlock()
	count := map[string]int{}
	for i := range n {
		count[string(fileBytes(filepath.Join(host, fmt.Sprintf("f%05d", i))))]++
	}
	anywhere := 0
	_ = filepath.WalkDir(host, func(p string, d os.DirEntry, _ error) error {
		if d != nil && !d.IsDir() && string(fileBytes(p)) == "current" {
			anywhere++
		}
		return nil
	})
	open := exists(j.path(journal))
	t.Logf("of %d current files: in place %v, anywhere on the disk %d. Undo offered: %v", n, count, anywhere, open)
	if anywhere != n {
		t.Error("LOST: the cleanup deleted current files while the swap was still moving them")
	}
	if count["current"] != n && count["backup"] != n && !open {
		t.Error("missing data, and LYNK thinks nothing happened")
	}
}

func TestDeleteOneBackupAndCleanMove(t *testing.T) {
	t.Parallel()
	n := setup(t)
	publishFixture(t, n, "one")
	n.call(true, "backup", "demo")
	n.call(true, "backup", "demo")
	root := backupStore(n, "one")
	ids := backups(root)
	// A damaged copy stops neither the older one nor the next.
	must(t, os.Truncate(filepath.Join(root, ids[1], "manifest.json"), 100))
	n.call(true, "restore", "demo", "--copy", ids[0])
	n.call(true, "backup", "demo")
	n.call(true, "backup", "demo", "--rm", ids[1])
	if got := backups(root); len(got) != 2 || got[0] != ids[0] || got[1] == ids[1] {
		t.Fatal("wrong copy removed")
	}
	n.call(true, "restore", "demo")
	n.call(true, "move", "demo", "one")
	archive := n.Node["two"].Data("moved-sites", "demo")
	if files, _ := os.ReadDir(archive); len(files) != 1 {
		t.Fatal("move lost the original")
	}
	n.call(true, "clean", "demo", "--on", "two")
	if files, _ := os.ReadDir(archive); len(files) != 0 {
		t.Fatal("old move copy remained")
	}
	if !exists(n.Node["one"].Data("sites", "demo", "data", "photo")) {
		t.Fatal("clean affected the new machine")
	}
}
