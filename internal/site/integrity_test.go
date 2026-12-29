package site

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

func stackFixture(t *testing.T, nw *network, hosts ...string) (*job, Site) {
	t.Helper()
	s := Site{Name: "demo", On: "two", Kind: "stack", Version: 1, Port: 8500, Inner: 80, Service: "web", Compose: "compose.yaml", Stopped: time.Now(), Backup: &Backup{To: "one", Keep: 7}}
	for i, h := range hosts {
		s.Data = append(s.Data, Folder{Host: h, Inside: fmt.Sprintf("/d%d", i)})
	}
	m := nw.hosts["two"]
	saveFixture(t, m, s)
	j := m.lock("demo")
	must(t, os.MkdirAll(j.dir, 0700))
	t.Cleanup(func() {
		for _, h := range hosts {
			if exists(h) {
				_ = j.volume(context.Background(), h, true, nil, nil, `find . -mindepth 1 -delete`)
			}
		}
	})
	return j, s
}
func saveFixture(t *testing.T, m *manager, s Site) {
	t.Helper()
	_, e := m.Save(t.Context(), "test", "site", func(settings.Files) (map[string]string, error) {
		return map[string]string{"sites/demo.yaml": settings.Encode(s)}, nil
	})
	must(t, e)
	for range 200 {
		if v, e := Get(m.Settings(), "demo"); e == nil && settings.Encode(v) == settings.Encode(s) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("settings did not arrive")
}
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
func findCopies(dir, name string) (found []string) {
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
		if d != nil && d.Name() == name {
			found = append(found, p)
		}
		return nil
	})
	return
}

func TestRecoveryUndoKeepsNewFiles(t *testing.T) {
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	write(t, filepath.Join(host, "old"), "old")
	j, s := stackFixture(t, nw, host)
	_, e := j.backup(t.Context(), s)
	must(t, e)
	r, e := j.Peer(t.Context(), "one", "GET", "/site/copy/demo", nil, nil)
	must(t, e)
	defer r.Body.Close()
	must(t, os.MkdirAll(j.dir, 0700))
	tmp, e := os.MkdirTemp(j.dir, ".restore-")
	must(t, e)
	must(t, j.receiveData(t.Context(), s, r.Body, tmp, false))
	j.unlock() // the daemon dies here and comes back
	m := nw.hosts["two"]
	m.cleanPartials()
	j = m.lock("demo")
	if e := j.deploy(t.Context(), request{Action: "start"}, &s, nil); e == nil {
		t.Fatal("start allowed during restore", e)
	}
	j.inspect(t.Context(), s)
	t.Log("status:", j.st.State, j.st.Text)
	j.unlock()
	write(t, filepath.Join(host, "photo-of-today"), "new") // the app runs and people use it
	t.Log(nw.call(true, "restore", "demo", "--undo"))
	if found := findCopies(host, "photo-of-today"); len(found) == 0 {
		t.Fatal("LOST: the undo deleted a file written after the restore. No copy exists")
	}
}

func TestRecoveryUndoRefusedAfterMove(t *testing.T) {
	testHelper(t)
	nw := setup(t)
	src, dst := t.TempDir(), t.TempDir()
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
	d := nw.hosts["one"].lock("demo")
	defer func() {
		_ = d.volume(context.Background(), dst, true, nil, nil, `find . -mindepth 1 -delete`)
	}()
	d.receiving = true
	must(t, d.receive(t.Context(), body, dest))
	saveFixture(t, nw.hosts["one"], dest) // the switch is saved: "one" has the site now
	d.unlock()                            // and dies before, or fails in, incoming.cleanup
	nw.hosts["one"].cleanPartials()
	write(t, filepath.Join(dst, "photo-of-today"), "new")
	d = nw.hosts["one"].lock("demo")
	d.inspect(t.Context(), dest)
	t.Log("status:", d.st.State, d.st.Text)
	d.unlock()
	nw.call(false, "restore", "demo", "--undo")
	if len(findCopies(dst, "photo")) == 0 || len(findCopies(dst, "photo-of-today")) == 0 {
		left, _ := os.ReadDir(dst)
		t.Fatal("LOST: the undo emptied the live site on its new machine. Left:", left)
	}
}

func TestRecoveryHardLinkAcrossResume(t *testing.T) {
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	write(t, filepath.Join(host, "a"), "data")
	must(t, os.Link(filepath.Join(host, "a"), filepath.Join(host, "b")))
	j, s := stackFixture(t, nw, host)
	defer j.unlock()
	cutBackup(t, nw, j, s, "a")
	_, e := j.backup(t.Context(), s)
	must(t, e)
	_, e = j.backup(t.Context(), s) // the next night takes over the wrong record
	must(t, e)
	if e = j.restore(t.Context(), s, request{}); e != nil {
		t.Fatal("two backups reported success, neither can be restored:", e)
	}
}

func TestRecoveryHardLinkOutside(t *testing.T) {
	testHelper(t)
	for _, kind := range []string{"excluded", "nested folder", "elsewhere"} {
		t.Run(kind, func(t *testing.T) {
			nw := setup(t)
			root := t.TempDir()
			host := filepath.Join(root, "host")
			write(t, filepath.Join(host, "a"), "data")
			other := filepath.Join(host, "sub", "b")
			hosts := []string{host}
			switch kind {
			case "nested folder":
				hosts = append(hosts, filepath.Dir(other))
			case "elsewhere":
				other = filepath.Join(root, "b")
			}
			must(t, os.MkdirAll(filepath.Dir(other), 0700))
			must(t, os.Link(filepath.Join(host, "a"), other))
			j, s := stackFixture(t, nw, hosts...)
			defer j.unlock()
			if kind == "excluded" {
				s.Backup.Exclude = []string{"sub"}
			}
			_, e := j.backup(t.Context(), s)
			must(t, e)
			if kind == "excluded" {
				must(t, os.RemoveAll(filepath.Join(host, "sub")))
			}
			if e = j.restore(t.Context(), s, request{}); e != nil {
				t.Error("backup reported success and cannot be restored:", e)
			}
		})
	}
}

func TestRecoveryTouchedDuringBackup(t *testing.T) {
	testHelper(t)
	for _, what := range []string{"touch", "same size write", "new file beside it"} {
		t.Run(what, func(t *testing.T) {
			nw := setup(t)
			host := t.TempDir()
			write(t, filepath.Join(host, "photo"), "photo")
			write(t, filepath.Join(host, "sub", "log"), "one")
			j, s := stackFixture(t, nw, host)
			defer j.unlock()
			body, e := j.stream(t.Context(), s, snapshot{}, false) // listed. Packing waits for the reader
			must(t, e)
			switch what {
			case "touch":
				must(t, os.Chtimes(filepath.Join(host, "sub", "log"), time.Now(), time.Now().Add(time.Second)))
			case "same size write":
				must(t, os.WriteFile(filepath.Join(host, "sub", "log"), []byte("two"), 0600))
			default:
				write(t, filepath.Join(host, "sub", "new"), "new")
			}
			defer body.Close()
			res, err := j.Peer(t.Context(), "one", "PUT", "/site/copy/demo?keep=7", nil, body)
			if err == nil {
				res.Body.Close()
			} else {
				_, err = j.backup(t.Context(), s)
				must(t, err)
			}
			if e = j.restore(t.Context(), s, request{}); e != nil {
				t.Fatal("backup reported success and cannot be restored:", e)
			}
		})
	}
}

func TestRecoveryResumeKeepsFullCopy(t *testing.T) {
	nw := setup(t)
	j := nw.hosts["two"].lock("demo")
	defer j.unlock()
	s := Site{Name: "demo", On: "two", Kind: "static", Backup: &Backup{To: "one"}}
	for i := range 20 {
		write(t, j.path("data", fmt.Sprintf("f%02d", i)), strings.Repeat("x", 1<<20))
	}
	_, e := j.backup(t.Context(), s)
	must(t, e)
	size := func() int {
		var prev snapshot
		must(t, j.JSON(t.Context(), "one", "GET", "/site/copy/demo?dir=&list=1", nil, &prev))
		r, e := j.stream(t.Context(), s, prev, false)
		must(t, e)
		defer r.Close()
		n, e := io.Copy(io.Discard, r)
		must(t, e)
		return int(n)
	}
	write(t, j.path("data", "f00"), "changed")
	write(t, j.path("data", "f01"), "changed")
	before := size()
	cutBackup(t, nw, j, s, "f00")
	nw.Stop("one")
	startHost(nw, "one")
	after := size()
	t.Logf("next backup sends %d bytes before and %d bytes after one interruption", before, after)
	if after > before {
		t.Fatal("unchanged files are sent and stored again, though a complete copy exists")
	}
	_, e = j.backup(t.Context(), s)
	must(t, e)
	if !j.resumed {
		t.Fatal("did not report the resumed backup after a restart")
	}
}

func TestRecoveryGoneAfterPublish(t *testing.T) {
	nw := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "one")
	nw.call(true, "publish", "demo", dir)
	write(t, nw.Node["two"].Data("sites", "demo", "data", "file"), "photo")
	nw.call(true, "backup", "demo", "--to", "one")
	nw.call(true, "publish", "demo", dir) // version 2, the next backup would be tonight
	nw.Stop("two")
	nw.call(true, "move", "demo", "one", "--gone")
	if nw.site().Version != 1 {
		t.Fatal("recovered the wrong version")
	}
}
func TestRecoveryGoneRetry(t *testing.T) {
	nw := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "one")
	nw.call(true, "publish", "demo", dir)
	write(t, nw.Node["two"].Data("sites", "demo", "data", "file"), "photo")
	nw.call(true, "backup", "demo", "--to", "one")
	nw.Stop("two")
	store := nw.Node["one"].Data("site-backups", "demo")
	rec := recordPath(filepath.Join(store, backups(store)[0], "data"), "", "file")
	must(t, os.Rename(rec, rec+"x")) // any interruption: here the disk does not answer for a moment
	var b bytes.Buffer
	if trySite(t, &b, "move", "demo", "one", "--gone") == 0 {
		t.Fatal("missing record accepted")
	}
	must(t, os.Rename(rec+"x", rec))
	b.Reset()
	if trySite(t, &b, "move", "demo", "one", "--gone") != 0 {
		t.Fatal("the second try is refused for good:", b.String())
	}
}
func TestRecoveryGoneWhileAlive(t *testing.T) {
	nw := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "one")
	nw.call(true, "publish", "demo", dir)
	file := nw.Node["two"].Data("sites", "demo", "data", "file")
	write(t, file, "yesterday")
	nw.call(true, "backup", "demo", "--to", "one")
	write(t, file, "today")
	var b bytes.Buffer
	if trySite(t, &b, "move", "demo", "one", "--gone") == 0 { // "two" answers
		t.Fatalf("went back to %q while the machine with the newer data runs. %s", fileBytes(nw.Node["one"].Data("sites", "demo", "data", "file")), b.String())
	}
}
func TestRecoveryGoneWithoutKeys(t *testing.T) {
	nw := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "one")
	nw.call(true, "publish", "demo", dir)
	write(t, nw.Node["two"].Data("sites", "demo", "env"), "A=b\n")
	nw.call(true, "backup", "demo", "--to", "one") // no vault here, or a backup from before this version
	nw.Stop("two")
	out := nw.call(true, "move", "demo", "one", "--gone")
	if nw.site().Stopped.IsZero() || !strings.Contains(out, "Keys were missing") || !strings.Contains(out, "Backups are off") {
		t.Fatal("there are no keys, and it says:", out)
	}
}

func trySite(t *testing.T, b *bytes.Buffer, args ...string) int {
	t.Helper()
	return cli.Commands(Commands()).Main(t.Context(), append([]string{"site"}, args...), strings.NewReader(""), b, b)
}

func TestRecoveryExcludedNestedFolder(t *testing.T) {
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	child := filepath.Join(host, "media")
	write(t, filepath.Join(host, "db"), "db")
	write(t, filepath.Join(child, "film"), "only copy")
	j, s := stackFixture(t, nw, host, child)
	defer j.unlock()
	s.Backup.Exclude = []string{child}
	_, e := j.backup(t.Context(), s)
	must(t, e)
	must(t, j.restore(t.Context(), s, request{}))
	if !exists(filepath.Join(child, "film")) {
		t.Error("the restore took away a folder that is not in the backup")
	}
	must(t, j.cleanBefore(t.Context(), s))
	if len(findCopies(host, "film")) == 0 {
		t.Fatal("LOST: clean deleted the only copy")
	}
}

func TestRecoveryCancelDuringSwap(t *testing.T) {
	testHelper(t)
	for _, kind := range []string{"nested", "flat"} {
		t.Run(kind, func(t *testing.T) {
			nw := setup(t)
			host := t.TempDir()
			hosts := []string{host}
			if kind == "nested" {
				hosts = append(hosts, filepath.Join(host, "sub", "logs"))
				write(t, filepath.Join(hosts[1], "x"), "backup")
			}
			const n = 100
			for i := range n {
				must(t, os.WriteFile(filepath.Join(host, fmt.Sprintf("f%05d", i)), []byte("backup"), 0600))
			}
			j, s := stackFixture(t, nw, hosts...)
			_, e := j.backup(t.Context(), s)
			must(t, e)
			for i := range n {
				must(t, os.WriteFile(filepath.Join(host, fmt.Sprintf("f%05d", i)), []byte("current"), 0600))
			}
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
			code := cli.Commands(Commands()).Main(ctx, []string{"site", "restore", "demo"}, strings.NewReader(""), &b, &b) // Ctrl-C in the terminal
			t.Log("lynk site restore: exit", code, b.String())
			for m := nw.hosts["two"]; ; time.Sleep(100 * time.Millisecond) {
				if j = m.lock("demo"); j != nil { // the machine has finished with it
					break
				}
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
		})
	}
}

func TestRecoveryOneDamagedRecord(t *testing.T) {
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	for i := range 10 {
		write(t, filepath.Join(host, fmt.Sprint(i)), "photo")
	}
	j, s := stackFixture(t, nw, host)
	defer j.unlock()
	for range 3 {
		_, e := j.backup(t.Context(), s)
		must(t, e)
	}
	store := nw.Node["one"].Data("site-backups", "demo")
	ids := backups(store)
	// What a power cut on the backup machine leaves: records are not synced before the manifest is.
	must(t, os.Truncate(recordPath(filepath.Join(store, ids[0], "host0"), "", "5"), 0))
	_, e := j.backup(t.Context(), s)
	must(t, e)
	ids = backups(store)
	if err := j.restore(t.Context(), s, request{Copy: ids[0]}); err == nil || !strings.Contains(err.Error(), "host0/5") {
		t.Fatal("expected damaged path", err)
	}
	must(t, j.restore(t.Context(), s, request{Copy: ids[0], Skip: true}))
	if exists(filepath.Join(host, "5")) || !exists(filepath.Join(host, "4")) || len(j.skipped) == 0 {
		t.Fatal("wrong partial restore")
	}
	must(t, j.restore(t.Context(), s, request{}))
	if !exists(filepath.Join(host, "5")) {
		t.Fatal("did not repair damaged record")
	}
}

func TestRecoveryCommandsDuringBrokenRestore(t *testing.T) {
	testHelper(t)
	for _, verb := range []string{"backup", "rm"} {
		t.Run(verb, func(t *testing.T) {
			nw := setup(t)
			host := t.TempDir()
			for _, name := range []string{"a", "b"} {
				write(t, filepath.Join(host, name), "current")
			}
			j, _ := stackFixture(t, nw, host)
			// The daemon died after moving "a" away: exactly the first half of the swap script.
			stage := ".lynk-before-" + time.Now().UTC().Format(stamp)
			must(t, j.volume(t.Context(), host, true, nil, nil, `mkdir -p "$1/new" "$1/old"; tar --no-recursion -cf "$1/root.tar" .; mv ./a "$1/old/"`, "x", stage))
			must(t, j.mark(restoreRecord{Stage: stage, Folders: []string{host}}, "swapping"))
			j.tell()
			j.unlock()
			var b bytes.Buffer
			if trySite(t, &b, verb, "demo") == 0 {
				t.Fatal("allowed", verb, "during restore")
			}
		})
	}
}

func TestRecoveryMoveHubBlip(t *testing.T) {
	nw := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "ok")
	nw.call(true, "publish", "demo", dir, "--on", "one")
	m := nw.hosts["two"]
	src := nw.hosts["one"].lock("demo")
	s := nw.site()
	body, e := src.stream(t.Context(), s, snapshot{}, true)
	must(t, e)
	dest := s
	dest.On = "two"
	nw.Wait("settings", func() bool { _, e := Get(m.Settings(), "demo"); return e == nil })
	base := m.Settings().Data["sites/demo.yaml"]
	d := m.lock("demo")
	d.receiving = true
	must(t, d.receive(t.Context(), body, dest)) // these lines are what run() does for "receive"
	body.Close()
	src.unlock()
	nw.Stop("one")
	if e = d.deploy(t.Context(), request{Action: "receive", Base: base}, &dest, nil); e == nil {
		t.Fatal("expected a failed save")
	}
	t.Log("the move fails:", e)
	d.failedMove(t.Context(), dest)
	d.unlock()
	nw.Start("one", func(x *node.Daemon) {
		h := &manager{Daemon: x, told: Told{}}
		nw.hosts["one"] = h
		x.Mux.HandleFunc("POST /site/do", h.handle)
		x.Mux.HandleFunc("/site/copy/{name}", h.copy)
	})
	nw.Wait("hub", func() bool { _, e := m.Newest(t.Context()); return e == nil })
	for range 3 {
		m.stopMoved(t.Context()) // what the target does every 15 seconds
	}
	var b bytes.Buffer
	if trySite(t, &b, "move", "demo", "two") != 0 {
		t.Fatal("the hub is back and the move can never be repeated:", b.String())
	}
}

func TestRecoverySocket(t *testing.T) {
	testHelper(t)
	nw := setup(t)
	host, e := os.MkdirTemp("", "z")
	must(t, e)
	defer os.RemoveAll(host)
	l, e := net.Listen("unix", filepath.Join(host, "app.sock"))
	must(t, e)
	defer l.Close()
	write(t, filepath.Join(host, "photo"), "photo")
	j, s := stackFixture(t, nw, host)
	defer j.unlock()
	if result, err := j.backup(t.Context(), s); err != nil || !strings.Contains(result, "app.sock") {
		e = err
		t.Log(result)
		t.Fatal("no backup and no move while the app leaves a socket there:", e)
	}
}

func TestRecoveryResendAfterRestore(t *testing.T) {
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	for i := range 10 {
		write(t, filepath.Join(host, fmt.Sprint(i)), strings.Repeat("x", 1<<20))
	}
	j, s := stackFixture(t, nw, host)
	defer j.unlock()
	_, e := j.backup(t.Context(), s)
	must(t, e)
	size := func() int64 {
		var prev snapshot
		must(t, j.JSON(t.Context(), "one", "GET", "/site/copy/demo?dir=&list=1", nil, &prev))
		r, e := j.stream(t.Context(), s, prev, false)
		must(t, e)
		defer r.Close()
		n, e := io.Copy(io.Discard, r)
		must(t, e)
		return n
	}
	before := size()
	must(t, j.restore(t.Context(), s, request{}))
	after := size()
	t.Logf("%d bytes before, %d after the restore of the same files", before, after)
	if after > 1<<20 {
		t.Fatal("the backup disk needs room for everything a second time")
	}
}

func TestRecoveryStartSchedulesCleanup(t *testing.T) {
	nw := setup(t)
	m := nw.hosts["two"]
	saveFixture(t, m, Site{Name: "demo", On: "two", Kind: "stack", Version: 1, Port: 8500, Inner: 80, Service: "web", Stopped: time.Now()})
	dir := t.TempDir()
	must(t, os.MkdirAll(m.Data("sites", "demo"), 0700))
	must(t, node.WriteJSON(m.Data("sites", "demo", journal), restoreRecord{Step: "swapping", Stage: ".lynk-before-20260101T000000.000000000Z", Folders: []string{dir}}))
	bin := t.TempDir()
	write(t, filepath.Join(bin, "docker"), "#!/bin/sh\nsleep 4\n") // rm -rf of a big stage on a hard disk
	must(t, os.Chmod(filepath.Join(bin, "docker"), 0700))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	at := time.Now()
	m.cleanInBackground()
	if took := time.Since(at); took > 3*time.Second {
		t.Fatal("start blocked for", took, "(limit in the code: one hour for each site)")
	}
}

func TestRecoveryOrphanStage(t *testing.T) {
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	write(t, filepath.Join(host, "a"), "current")
	j, s := stackFixture(t, nw, host)
	defer j.unlock()
	stage := ".lynk-before-" + time.Now().UTC().Format(stamp)
	must(t, j.volume(t.Context(), host, true, nil, nil, `mkdir -p "$1/new" "$1/old"; echo big > "$1/new/big"; tar --no-recursion -cf "$1/root.tar" .`, "x", stage))
	must(t, j.mark(restoreRecord{Stage: stage, Folders: []string{host}}, "swapping"))
	must(t, j.undoRestore(t.Context(), s))
	if !exists(filepath.Join(host, stage, "new", "big")) || len(j.st.Before) == 0 {
		t.Fatal("undo lost the stage")
	}
	must(t, j.cleanBefore(t.Context(), s))
	if exists(filepath.Join(host, stage)) {
		t.Fatal("the downloaded copy stays on the disk, in no list, and no command deletes it")
	}
}

func TestRecoveryCutRootTar(t *testing.T) {
	testHelper(t)
	for _, size := range []int64{0, 100, 512, 1024} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			nw := setup(t)
			host := t.TempDir()
			write(t, filepath.Join(host, "a"), "current")
			j, s := stackFixture(t, nw, host)
			defer j.unlock()
			stage := ".lynk-before-" + time.Now().UTC().Format(stamp)
			must(t, j.volume(t.Context(), host, true, nil, nil, `mkdir -p "$1/new" "$1/old"; tar --no-recursion -cf "$1/root.tar" .; truncate -s "$2" "$1/root.tar"; mv a "$1/old/"`, "x", stage, fmt.Sprint(size)))
			must(t, j.mark(restoreRecord{Stage: stage, Folders: []string{host}}, "swapping"))
			must(t, j.undoRestore(t.Context(), s))
			if !exists(filepath.Join(host, "a")) || exists(j.path(journal)) {
				t.Fatal("undo did not finish")
			}
		})
	}
}

func TestDeleteOneBackupAndCleanMove(t *testing.T) {
	n := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "app")
	n.call(true, "publish", "demo", dir, "--to", "one")
	write(t, n.Node["two"].Data("sites", "demo", "data", "file"), "old")
	n.call(true, "backup", "demo")
	n.call(true, "backup", "demo")
	root := n.Node["one"].Data("site-backups", "demo")
	ids := backups(root)
	n.call(true, "backup", "demo", "--rm", ids[0])
	if got := backups(root); len(got) != 1 || got[0] != ids[1] {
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
	if !exists(n.Node["one"].Data("sites", "demo", "data", "file")) {
		t.Fatal("clean affected the new machine")
	}
}

func TestResumeLostHostTransfer(t *testing.T) {
	n := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "app")
	n.call(true, "publish", "demo", dir, "--to", "one")
	write(t, n.Node["two"].Data("sites", "demo", "data", "file"), "content")
	n.call(true, "backup", "demo")
	j := n.hosts["two"].lock("demo")
	defer j.unlock()
	path := "/site/copy/demo?copy=" + backups(n.Node["one"].Data("site-backups", "demo"))[0]
	for _, suffix := range []string{"", "&code=1"} {
		r, e := j.Peer(t.Context(), "one", "GET", path+suffix, nil, nil)
		must(t, e)
		body, e := io.ReadAll(r.Body)
		r.Body.Close()
		must(t, e)
		dest := filepath.Join(t.TempDir(), "cache")
		write(t, dest+".part", string(body[:len(body)/2]))
		f, e := j.download(t.Context(), "one", path+suffix, dest)
		must(t, e)
		got, e := io.ReadAll(f)
		f.Close()
		must(t, e)
		if suffix == "&code=1" {
			var spec backupSpec
			must(t, j.JSON(t.Context(), "one", "GET", path+"&spec=1", nil, &spec))
			if spec.SourceHash == "" {
				t.Fatal("missing source checksum")
			}
			write(t, dest, "damaged")
			r, e := j.sourceDownload(t.Context(), "one", path+suffix, dest, spec.SourceHash)
			must(t, e)
			got, e = io.ReadAll(r)
			r.Close()
			must(t, e)
		}
		if !bytes.Equal(got, body) {
			t.Fatal("different bytes after resuming transfer")
		}
	}
}

func TestSkipDamagedDirectoryKeepsChildren(t *testing.T) {
	n := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "app")
	n.call(true, "publish", "demo", dir, "--to", "one")
	data := n.Node["two"].Data("sites", "demo", "data")
	write(t, filepath.Join(data, "sub", "good"), "original")
	n.call(true, "backup", "demo")
	store := n.Node["one"].Data("site-backups", "demo")
	for _, name := range []string{".", "sub"} {
		must(t, os.Truncate(recordPath(filepath.Join(store, backups(store)[0], "data"), "", name), 0))
	}
	write(t, filepath.Join(data, "sub", "good"), "current")
	n.call(false, "restore", "demo")
	out := n.call(true, "restore", "demo", "--skip-damaged")
	if !strings.Contains(out, "data/sub") || string(fileBytes(filepath.Join(data, "sub", "good"))) != "original" {
		t.Fatal("did not report damaged metadata or recover its child")
	}
}

// Disconnect after handing the backup receiver its inventory. The receiver
// has enough local records to do the rest without another network read.
type cancelInventory struct {
	io.Reader
	cancel context.CancelFunc
}

func (r cancelInventory) Read(b []byte) (int, error) {
	n, e := r.Reader.Read(b)
	if bytes.Contains(b[:n], []byte{'\n'}) {
		r.cancel()
	}
	return n, e
}

func TestDisconnectedIncrementalBackup(t *testing.T) {
	n := setup(t)
	_, data := publishFixture(t, n, "one")
	for i := range 100 {
		write(t, filepath.Join(data, fmt.Sprint(i)), "unchanged")
	}
	n.call(true, "backup", "demo")
	store := backupStore(n, "one")
	id := backups(store)[0]
	var prev snapshot
	must(t, readManifest(filepath.Join(store, id), &prev))
	prev.ID = id
	source := n.hosts["two"].lock("demo")
	body, e := source.stream(t.Context(), n.site(), prev, false)
	source.unlock()
	must(t, e)
	defer body.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "PUT", "/site/copy/demo", cancelInventory{body, cancel})
	req.SetPathValue("name", "demo")
	receiver := n.hosts["one"]
	receiver.copy(httptest.NewRecorder(), req)
	if ctx.Err() == nil {
		t.Fatal("did not send inventory")
	}
	if _, busy := receiver.busy.Load("backup/demo"); busy {
		t.Fatal("receiver did not release backup")
	}
	linked, _ := filepath.Glob(filepath.Join(store, ".resume-*", "data", "records", "*", "*"))
	if len(linked) > 0 || len(backups(store)) != 1 {
		t.Fatal("continued a disconnected backup")
	}
	n.call(true, "backup", "demo")
	if len(backups(store)) != 2 {
		t.Fatal("retry did not commit")
	}
}
