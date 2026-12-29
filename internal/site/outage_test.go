package site

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
	"golang.org/x/sys/unix"
)

func startHost(nw *network, name string) {
	nw.Start(name, func(x *node.Daemon) {
		h := &manager{Daemon: x, told: Told{}}
		nw.hosts[name] = h
		x.Mux.HandleFunc("POST /site/do", h.handle)
		x.Mux.HandleFunc("/site/copy/{name}", h.copy)
	})
}

func threeMachines(t *testing.T) *network {
	nw := &network{testnet.New(t, "one", "two", "three"), t, map[string]*manager{}}
	old := reportTrouble
	reportTrouble = func(context.Context, *node.Node, notify.Trouble) error { return nil }
	t.Cleanup(func() { reportTrouble = old })
	before := place
	t.Cleanup(func() { place = before })
	place = func(_ context.Context, _ *node.Node, need machine.Need) (machine.Choice, error) {
		return machine.Choice{Machine: need.Only, Why: "room"}, nil
	}
	for _, n := range []string{"one", "two", "three"} {
		startHost(nw, n)
	}
	t.Setenv("LYNK_HOME", nw.Node["one"].Home)
	return nw
}
func publishFixture(t *testing.T, nw *network, to string) (dir, data string) {
	dir = t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "app")
	nw.call(true, "publish", "demo", dir, "--on", "two", "--to", to)
	data = nw.Node["two"].Data("sites", "demo", "data")
	write(t, filepath.Join(data, "photo"), "photo")
	return
}
func backupStore(nw *network, on string) string { return nw.Node[on].Data("site-backups", "demo") }

func runSite(t *testing.T, args ...string) (string, bool) {
	t.Helper()
	var b bytes.Buffer
	code := trySite(t, &b, args...)
	t.Logf("lynk site %s: exit %d  %s", strings.Join(args, " "), code, strings.TrimSpace(b.String()))
	return b.String(), code == 0
}

func editBackup(t *testing.T, store string, do func(*Site)) {
	t.Helper()
	for _, id := range backups(store) {
		file := filepath.Join(store, id, "manifest.json")
		var snap snapshot
		must(t, read(file, &snap))
		var s Site
		must(t, settings.Decode(snap.Spec, &s))
		do(&s)
		snap.Spec = settings.Encode(s)
		must(t, writeManifest(filepath.Dir(file), snap))
	}
}

func TestRecoveryGoneDamagedRecord(t *testing.T) {
	nw := setup(t)
	_, data := publishFixture(t, nw, "one")
	write(t, filepath.Join(data, "other"), "other")
	nw.call(true, "backup", "demo")
	nw.call(true, "backup", "demo")
	nw.Stop("two")
	store := backupStore(nw, "one")
	ids := backups(store)
	must(t, os.Truncate(recordPath(filepath.Join(store, ids[1], "data"), "", "other"), 0)) // shared with the older copy
	nw.call(false, "move", "demo", "one", "--gone")
	nw.call(true, "backup", "demo", "--rm", ids[1])
	out := nw.call(true, "move", "demo", "one", "--gone", "--copy", ids[0], "--skip-damaged")
	if !strings.Contains(out, "data/other") || string(fileBytes(nw.Node["one"].Data("sites", "demo", "data", "photo"))) != "photo" {
		t.Fatal("lost a good file or omitted the damage report")
	}
}

func TestRecoveryGoneOtherMount(t *testing.T) {
	nw := setup(t)
	publishFixture(t, nw, "one")
	nw.call(true, "backup", "demo")
	editBackup(t, backupStore(nw, "one"), func(s *Site) { s.WaitFor = []string{"/mnt/family-disk"} })
	nw.Stop("two")
	if _, ok := runSite(t, "move", "demo", "one", "--gone"); ok {
		return
	}
	runSite(t, "set", "demo", "--wait-for", "")
	if _, ok := runSite(t, "move", "demo", "one", "--gone"); !ok {
		t.Fatal("a backup can only be recovered on a machine with a disk mounted at the very same path")
	}
}

func TestRecoveryReturnedMachineBlocked(t *testing.T) {
	nw := setup(t)
	_, data := publishFixture(t, nw, "one")
	nw.call(true, "backup", "demo")
	write(t, filepath.Join(data, "photo"), "newer")
	nw.Stop("two")
	nw.call(true, "move", "demo", "one", "--gone")
	startHost(nw, "two")
	nw.Wait("settings", func() bool { s, e := Get(nw.hosts["two"].Settings(), "demo"); return e == nil && s.On == "one" })
	for range 3 {
		nw.hosts["two"].stopMoved(t.Context())
	}
	if len(findCopies(nw.Node["two"].Data(), "photo")) == 0 {
		t.Fatal("LOST the newer data")
	}
	runSite(t, "clean", "demo", "--on", "two")
	if _, ok := runSite(t, "move", "demo", "two"); !ok {
		out, _ := runSite(t, "show", "demo")
		t.Fatal("the site can never go back. show names the leftover folder:", strings.Contains(out, data))
	}
}

func TestRecoveryGoneTwice(t *testing.T) {
	nw := setup(t)
	publishFixture(t, nw, "one")
	nw.call(true, "backup", "demo")
	nw.Stop("two")
	store := backupStore(nw, "one")
	rec := recordPath(filepath.Join(store, backups(store)[0], "data"), "", "photo")
	must(t, os.Rename(rec, rec+"x"))
	runSite(t, "move", "demo", "one", "--gone")
	must(t, os.Rename(rec+"x", rec))
	startHost(nw, "two")
	nw.call(true, "backup", "demo")
	nw.Stop("two")
	nw.hosts["one"].stopMoved(t.Context())
	if _, ok := runSite(t, "move", "demo", "one", "--gone"); !ok {
		t.Fatal("the leftovers of the first try block every later one")
	}
}

func TestRecoveryFailedMoveLeftover(t *testing.T) {
	testHelper(t)
	nw := setup(t)
	src, dst := t.TempDir(), t.TempDir()
	write(t, filepath.Join(src, "photo"), "photo")
	j, s := stackFixture(t, nw, src)
	write(t, filepath.Join(j.version(1), "version.json"), "{}")
	j.tell()
	body, e := j.stream(t.Context(), s, snapshot{}, true)
	must(t, e)
	dest := s
	dest.On, dest.Data, dest.Backup = "one", []Folder{{Host: dst, Inside: "/d0"}}, nil
	d := nw.hosts["one"].lock("demo")
	defer func() { _ = d.volume(context.Background(), dst, true, nil, nil, `find . -mindepth 1 -delete`) }()
	d.receiving = true
	must(t, d.receive(t.Context(), body, dest)) // what run() does for "receive"
	body.Close()
	d.failedMove(t.Context(), dest) // and after deploy failed
	d.unlock()
	j.unlock()
	if out := nw.call(true, "show", "demo", "--json"); !strings.Contains(out, dst) {
		t.Fatal("no remote set-aside copy")
	}
	nw.call(true, "clean", "demo", "--on", "one")
	out, _ := runSite(t, "show", "demo")
	if left := findCopies(dst, "photo"); len(left) > 0 {
		t.Fatal("a full copy stays for good:", left, "show names it:", strings.Contains(out, dst))
	}
}

func TestRecoveryExcludedParentOwner(t *testing.T) {
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	j, s := stackFixture(t, nw, host)
	defer j.unlock()
	s.Backup.Exclude = []string{"app/cache"}
	must(t, j.volume(t.Context(), host, true, nil, nil, `mkdir -p app/cache; echo x > app/db; echo y > app/cache/y; chown -R 999:999 app; chmod 750 app`))
	_, e := j.backup(t.Context(), s)
	must(t, e)
	must(t, j.volume(t.Context(), host, true, nil, nil, `find . -mindepth 1 -delete`))
	must(t, j.restore(t.Context(), s, request{}))
	var b bytes.Buffer
	must(t, j.volume(t.Context(), host, false, nil, &b, `stat -c '%u:%g %a' app`))
	if got := strings.TrimSpace(b.String()); got != "999:999 750" {
		t.Fatal("the app cannot write to its own folder any more. It was 999:999 750 and is", got)
	}
}

func TestRecoveryCleanAfterRm(t *testing.T) {
	nw := setup(t)
	dir, data := publishFixture(t, nw, "one")
	nw.call(true, "backup", "demo")
	nw.call(true, "restore", "demo")
	nw.call(true, "rm", "demo")
	runSite(t, "clean", "demo")
	runSite(t, "clean", "demo", "--on", "two")
	nw.call(true, "publish", "demo", dir, "--on", "two")
	runSite(t, "clean", "demo")
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(data), ".lynk-before-*")); len(left) > 0 {
		t.Fatal("still there, also after publishing the name again:", left)
	}
}

func TestRecoveryJournalAfterRm(t *testing.T) {
	nw := setup(t)
	dir, _ := publishFixture(t, nw, "one")
	nw.call(true, "backup", "demo")
	j := nw.hosts["two"].lock("demo")
	stage := ".lynk-before-" + time.Now().UTC().Format(stamp)
	must(t, os.MkdirAll(j.path(stage), 0700))
	must(t, os.Rename(j.path("data"), j.path(stage, "old"))) // the crash is between the two renames
	must(t, j.mark(restoreRecord{Static: true, Stage: stage, Folders: []string{j.dir}}, "swapping"))
	j.unlock()
	nw.Stop("two")
	nw.call(true, "rm", "demo", "--gone")
	startHost(nw, "two")
	m := nw.hosts["two"]
	nw.Wait("settings", func() bool { _, e := Get(m.Settings(), "demo"); return e != nil })
	m.cleanPartials()
	for range 3 {
		m.stopMoved(t.Context())
	}
	runSite(t, "restore", "demo", "--undo")
	if _, ok := runSite(t, "publish", "demo", dir, "--on", "two"); !ok {
		t.Fatal("no command undoes it, and the name cannot be used on that machine")
	}
}

func TestRecoveryGoneBadDownload(t *testing.T) {
	nw := threeMachines(t)
	_, data := publishFixture(t, nw, "one")
	write(t, filepath.Join(data, "big"), strings.Repeat("x", 1<<20))
	nw.call(true, "backup", "demo")
	nw.Stop("two")
	id := backups(backupStore(nw, "one"))[0]
	j := nw.hosts["three"].lock("demo")
	cache, e := j.downloadDir(t.Context(), j.dir, "data", id)
	must(t, e)
	store := filepath.Join(backupStore(nw, "one"), id, "data")
	for _, name := range []string{"photo", "big"} {
		v := fileBytes(recordPath(store, "", name))
		if name == "big" {
			v[len(v)-10] ^= 1
		}
		write(t, recordPath(cache, "", name), string(v))
	}
	j.unlock()
	nw.Stop("three")
	startHost(nw, "three")
	out := nw.call(true, "move", "demo", "three", "--gone")
	if !strings.Contains(out, "Resumed") || string(fileBytes(j.path("data", "big"))) != strings.Repeat("x", 1<<20) {
		t.Fatal("did not resume intact files or repair corrupted bytes")
	}
}

func TestRecoveryBadManifestBlocksAll(t *testing.T) {
	nw := setup(t)
	publishFixture(t, nw, "one")
	for range 3 {
		nw.call(true, "backup", "demo")
	}
	store := backupStore(nw, "one")
	ids := backups(store)
	must(t, os.Truncate(filepath.Join(store, ids[2], "manifest.json"), 100))
	_, restore := runSite(t, "restore", "demo", "--copy", ids[0])
	_, backup := runSite(t, "backup", "demo")
	out, _ := runSite(t, "show", "demo")
	if !restore || !backup {
		t.Fatalf("restore of an older good copy: %v, new backup: %v, show names the bad copy: %v", restore, backup, strings.Contains(out, ids[2]))
	}
}

func TestRecoveryGoneAppDoesNotStart(t *testing.T) {
	nw := setup(t)
	dir, _ := publishFixture(t, nw, "one")
	nw.call(true, "backup", "demo")
	editBackup(t, backupStore(nw, "one"), func(s *Site) { s.Health = "/missing" })
	nw.Stop("two")
	nw.call(false, "move", "demo", "one", "--gone")
	if nw.site().On != "one" || nw.site().Stopped.IsZero() {
		t.Fatal("failed startup left the data without a host")
	}
	nw.call(true, "logs", "demo")
	nw.call(true, "set", "demo", "--health", "/")
	nw.call(true, "publish", "demo", dir)
	nw.call(true, "start", "demo")
}

func TestRecoveryDeadDiskLiveMachine(t *testing.T) {
	nw := setup(t)
	publishFixture(t, nw, "one")
	nw.call(true, "backup", "demo")
	s := nw.site()
	s.WaitFor = []string{"/mnt/family-disk"}
	saveFixture(t, nw.hosts["one"], s)
	nw.Wait("settings", func() bool { s, _ := Get(nw.hosts["two"].Settings(), "demo"); return len(s.WaitFor) > 0 })
	_, move := runSite(t, "move", "demo", "one")
	_, gone := runSite(t, "move", "demo", "one", "--gone")
	if !move && !gone {
		t.Fatal("move wants the dead disk, and --gone wants the machine to be off")
	}
}

func TestRecoveryEmptyJournal(t *testing.T) {
	for _, text := range []string{"", `{"Step": "swap`} {
		t.Run(text, func(t *testing.T) {
			nw := setup(t)
			publishFixture(t, nw, "one")
			j := nw.hosts["two"].lock("demo")
			must(t, os.WriteFile(j.path(journal), []byte(text), 0600))
			j.unlock()
			nw.hosts["two"].cleanPartials()
			for _, args := range [][]string{{"restore", "demo", "--undo"}, {"start", "demo"}, {"backup", "demo"}, {"rm", "demo"}} {
				if _, ok := runSite(t, args...); ok {
					return
				}
			}
			t.Fatal("no command ends this state")
		})
	}
}

func TestRecoveryCheckOutlivesCaller(t *testing.T) {
	nw := setup(t)
	publishFixture(t, nw, "one")
	nw.call(true, "backup", "demo")
	store := backupStore(nw, "one")
	id := backups(store)[0]
	must(t, os.Truncate(recordPath(filepath.Join(store, id, "data"), "", "photo"), 12<<30)) // sparse: time without disk
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	at := time.Now()
	res, e := nw.Node["two"].Peer(ctx, "one", "GET", "/site/copy/demo?copy="+id, nil, nil)
	must(t, e)
	if time.Since(at) > time.Second {
		t.Fatal("manifest blocked behind record validation")
	}
	cancel()
	res.Body.Close()
	nw.Wait("download lock released", func() bool { _, busy := nw.hosts["one"].busy.Load("backup/demo"); return !busy })
}

func bytesRead(t *testing.T) (n int64) {
	b, e := os.ReadFile("/proc/self/io")
	must(t, e)
	_, e = fmt.Sscanf(string(b), "rchar: %d", &n)
	must(t, e)
	return
}

func TestRecoveryFinalPassReads(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs Linux process counters")
	}
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	const n, size = 2000, 50 << 10
	for i := range n {
		must(t, os.WriteFile(filepath.Join(host, fmt.Sprintf("f%05d", i)), bytes.Repeat([]byte{byte(i)}, size), 0600))
	}
	j, s := stackFixture(t, nw, host)
	defer j.unlock()
	_, e := j.backup(t.Context(), s)
	must(t, e)
	_, e = j.copyData(t.Context(), s, "&warm=1") // without warmKey, which leaves out the files of the last minute
	must(t, e)
	before := bytesRead(t)
	at := time.Now()
	_, e = j.copyData(t.Context(), s, "&final=1")
	must(t, e)
	times := float64(bytesRead(t)-before) / float64(n*size)
	t.Logf("final pass: %s, reads %.1f times all small records", time.Since(at).Round(time.Millisecond), times)
	if times > 2 {
		t.Fatal("small records are read again and again while the site is stopped")
	}
}

func TestBackupScale(t *testing.T) {
	n := 0
	fmt.Sscan(os.Getenv("LYNK_BACKUP_FILES"), &n)
	if n == 0 {
		t.Skip("set LYNK_BACKUP_FILES")
	}
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	for i := range n {
		p := filepath.Join(host, "storage", "blocks", "0a1b2c3d-0000-4000-8000-000000000000", fmt.Sprintf("%02x", i%256), fmt.Sprintf("%040x", i))
		if i < 256 {
			must(t, os.MkdirAll(filepath.Dir(p), 0700))
		}
		must(t, os.WriteFile(p, make([]byte, 1024), 0600))
	}
	j, s := stackFixture(t, nw, host)
	defer j.unlock()
	took := func(what string, do func() error) {
		must(t, os.WriteFile("/proc/self/clear_refs", []byte("5"), 0600)) // resets the peak
		at, bytes := time.Now(), bytesRead(t)
		must(t, do())
		status := string(fileBytes("/proc/self/status"))
		_, peak, _ := strings.Cut(status, "VmHWM:")
		peak, _, _ = strings.Cut(peak, "\n")
		t.Logf("%-26s %8s  peak %s  read %d MB", what, time.Since(at).Round(10*time.Millisecond), strings.TrimSpace(peak), (bytesRead(t)-bytes)>>20)
	}
	took("first backup", func() error { _, e := j.backup(t.Context(), s); return e })
}

func TestUpdateGuard(t *testing.T) {
	n := &node.Node{Home: t.TempDir()}
	release, e := operation(n)
	must(t, e)
	if done, e := machine.SiteOperation(n, true); e == nil {
		done()
		t.Fatal("updated during transfer")
	}
	release()
	done, e := machine.SiteOperation(n, true)
	must(t, e)
	defer done()
	if unlock, e := operation(n); e == nil {
		unlock()
		t.Fatal("started a transfer during update")
	}
}

func TestRestartBetweenMovePasses(t *testing.T) {
	testHelper(t)
	n := threeMachines(t)
	src, dst := t.TempDir(), t.TempDir()
	write(t, filepath.Join(src, "kept"), strings.Repeat("x", 1<<20))
	write(t, filepath.Join(src, "changed"), "first")
	j, s := stackFixture(t, n, src)
	j.tell()
	write(t, filepath.Join(j.version(1), "version.json"), "{}")
	dest := s
	dest.On = "three"
	dest.Data = []Folder{{Host: dst, Inside: "/d0"}}
	q := request{Name: s.Name, Spec: settings.Encode(dest), Base: settings.Encode(s), Dest: dest.On}
	prev, e := j.prime(t.Context(), q, s, snapshot{})
	must(t, e)
	j.unlock()
	if len(prev.Folders["host0"]) != 2 {
		t.Fatal("missing first pass")
	}
	clean := func() {
		job := n.hosts["three"].lock(s.Name)
		defer job.unlock()
		must(t, job.volume(context.Background(), dst, true, nil, nil, "find . -mindepth 1 -delete"))
	}
	defer clean()
	kept, e := os.Stat(filepath.Join(dst, prev.ID, "new", "kept"))
	must(t, e)
	n.Stop("three")
	startHost(n, "three")
	write(t, filepath.Join(src, "changed"), "second")
	out := n.call(true, "move", "demo", "three", "--data", dst+":/d0")
	now, e := os.Stat(filepath.Join(dst, "kept"))
	must(t, e)
	if !os.SameFile(kept, now) || string(fileBytes(filepath.Join(dst, "changed"))) != "second" || !strings.Contains(out, "Resumed") {
		t.Fatal("move did not reuse the staged file or transfer the change")
	}
}

func TestShowRemoteTransfer(t *testing.T) {
	n := threeMachines(t)
	publishFixture(t, n, "one")
	j := n.hosts["three"].lock("demo")
	defer j.unlock()
	m := j.measure("Moving", snapshot{Folders: map[string][]entry{"data": {{Size: 123}}}})
	defer m.finish()
	var out struct{ State State }
	b := n.call(true, "show", "demo", "--json")
	must(t, json.Unmarshal([]byte(b), &out))
	if p := out.State.Progress; p == nil || p.Action != "Moving" || p.TotalFiles != 1 || p.TotalBytes != 123 {
		t.Fatal("show did not include the transfer on the busy destination")
	}
}

// Listing should cost the same even when each inventory is 100 MiB.
func TestShowReadsOnlySummaries(t *testing.T) {
	n := setup(t)
	publishFixture(t, n, "one")
	for i := range 7 {
		dir := filepath.Join(backupStore(n, "one"), time.Unix(int64(i), 0).UTC().Format(stamp))
		path := filepath.Join(dir, "manifest.json")
		write(t, path, "")
		must(t, os.Truncate(path, 100<<20))
		info, err := os.Stat(path)
		must(t, err)
		must(t, node.WriteJSON(filepath.Join(dir, "summary.json"), summary{
			Length: info.Size(), Modified: info.ModTime().UnixNano(), copyInfo: copyInfo{Files: 300000, Size: 421 << 30, Version: 1},
		}))
	}
	var before int64
	if runtime.GOOS == "linux" {
		before = bytesRead(t)
	}
	start := time.Now()
	b := n.call(true, "show", "demo", "--json")
	var got struct{ Backups []copyInfo }
	must(t, json.Unmarshal([]byte(b), &got))
	if len(got.Backups) != 7 {
		t.Fatal("missing backup summaries")
	}
	for _, copy := range got.Backups {
		if copy.Damaged || copy.Files != 300000 || copy.Size != 421<<30 {
			t.Fatal("bad summary")
		}
	}
	if runtime.GOOS == "linux" {
		used := bytesRead(t) - before
		t.Logf("show: %v, %d bytes read", time.Since(start), used)
		if used > 10<<20 {
			t.Fatal("show opened the large inventories")
		}
	}
}

func moveFixture(t *testing.T) (nw *network, src, dst string) {
	testHelper(t)
	nw = threeMachines(t)
	src, dst = t.TempDir(), t.TempDir()
	j, _ := stackFixture(t, nw, src)
	write(t, filepath.Join(j.version(1), "version.json"), "{}")
	j.tell()
	j.unlock()
	t.Cleanup(func() {
		x := &job{manager: nw.hosts["three"], name: "cleanup", dir: t.TempDir()}
		prepareDelete(src)
		prepareDelete(dst)
		_ = x.volume(context.Background(), src, true, nil, nil, `find . -mindepth 1 -delete`)
		_ = x.volume(context.Background(), dst, true, nil, nil, `find . -mindepth 1 -delete`)
	})
	return
}

// treeSnapshot lists type, owner, mode, time, size, link groups and content of a folder.
func treeSnapshot(t *testing.T, m *manager, dir string) string {
	t.Helper()
	j := &job{manager: m, name: "zztree", dir: t.TempDir()}
	list, e := j.volumeList(t.Context(), dir)
	must(t, e)
	list = slices.DeleteFunc(list, func(v entry) bool { return strings.HasPrefix(v.Path, ".lynk-before-") })
	sortEntries(list)
	var b, sums bytes.Buffer
	for _, v := range list {
		fmt.Fprintf(&b, "%q %s %s %s %s %d %q %s\n", v.Path, v.Type, v.Mode, v.Owner, v.Time, v.Size*int64(len(strings.Trim(v.Type, "dl"))), v.Link, v.Group)
	}
	must(t, j.volume(t.Context(), dir, false, nil, &sums, `find . -path './.lynk-before-*' -prune -o -type f -print0 | sort -z | xargs -0 -r sha256sum`))
	return b.String() + sums.String()
}

// 1. A power cut in a long backup. A big record is shorter on disk than was written, but its line in "done" arrived.
func TestOutagePowerCutInBackup(t *testing.T) {
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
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
	defer j.unlock()
	cutBackup(t, nw, j, s, name)
	part, _ := filepath.Glob(filepath.Join(backupStore(nw, "one"), ".resume-*"))
	must(t, os.Truncate(recordPath(filepath.Join(part[0], "host0"), "", name), 128<<10)) // what ext4 had written by then
	out, e := j.backup(t.Context(), s)
	must(t, e)
	t.Log("the next backup says success:", out)
	for _, c := range nw.hosts["one"].copies(backupStore(nw, "one"), backups(backupStore(nw, "one"))) {
		t.Log("copy", c.ID, "damaged:", c.Damaged)
	}
	if e := j.restore(t.Context(), s, request{}); e != nil {
		t.Fatal("a backup that counts as good is not: ", e)
	}
}

// 2. restore --skip-damaged writes its download into the data folder as LYNK's own user. Databases own their folder.
func TestOutageSkipDamagedOwnedFolder(t *testing.T) {
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	write(t, filepath.Join(host, "good"), "good")
	write(t, filepath.Join(host, "bad"), "bad")
	j, s := stackFixture(t, nw, host)
	must(t, j.volume(t.Context(), host, true, nil, nil, `chown -R 999:999 .; chmod 755 .`)) // as /var/lib/mysql
	_, e := j.backup(t.Context(), s)
	must(t, e)
	write(t, filepath.Join(j.version(1), "version.json"), "{}")
	j.tell()
	j.unlock()
	id := backups(backupStore(nw, "one"))[0]
	must(t, os.Truncate(recordPath(filepath.Join(backupStore(nw, "one"), id, "host0"), "", "bad"), 0))
	runSite(t, "restore", "demo")
	if out, ok := runSite(t, "restore", "demo", "--skip-damaged"); !ok {
		t.Fatal("no command restores the good files:", out)
	}
}

// 3. The hub gets older settings for a moment: admin recover from a copy of up to 15 minutes ago, or admin undo of the move.
func TestOutageOldHubSetsLiveSiteAside(t *testing.T) {
	nw := setup(t)
	dir, _ := publishFixture(t, nw, "one")
	old := nw.site()
	nw.call(true, "move", "demo", "one")
	now := nw.site()
	live := nw.Node["one"].Data("sites", "demo", "data", "photo")
	write(t, live, "photo of today")
	saveFixture(t, nw.hosts["one"], old)
	nw.hosts["one"].stopMoved(t.Context())
	t.Log("live data still in place:", exists(live))
	saveFixture(t, nw.hosts["one"], now) // the person puts the settings right
	inspect := func() {
		nw.hosts["one"].stopMoved(t.Context())
		j := nw.hosts["one"].lock("demo")
		j.inspect(t.Context(), nw.site())
		if j.st.State != "live" {
			t.Errorf("did not resume from corrected settings: %s", j.st.Text)
		}
		j.unlock()
	}
	inspect()
	runSite(t, "start", "demo")
	runSite(t, "restore", "demo", "--undo")
	runSite(t, "publish", "demo", dir)
	inspect()
	if got := string(fileBytes(live)); got != "photo of today" {
		t.Fatalf("the site is %s with data %q. The live data is in %v and no command puts it back", nw.site().On, got, findCopies(nw.Node["one"].Data("moved-sites"), "photo"))
	}
}

// 4. The data disk dies during a restore, or while one is unfinished. The machine lives.
func TestOutageDeadDiskDuringRestore(t *testing.T) {
	nw := setup(t)
	publishFixture(t, nw, "one")
	nw.call(true, "backup", "demo")
	s := nw.site()
	s.WaitFor = []string{"/mnt/family-disk"}
	saveFixture(t, nw.hosts["one"], s)
	nw.Wait("settings", func() bool { s, _ := Get(nw.hosts["two"].Settings(), "demo"); return len(s.WaitFor) > 0 })
	j := nw.hosts["two"].lock("demo")
	must(t, j.mark(restoreRecord{Stage: ".lynk-before-" + time.Now().UTC().Format(stamp), Folders: []string{"/mnt/family-disk/files"}}, "swapping"))
	j.unlock()
	nw.hosts["two"].cleanPartials()
	for _, args := range [][]string{{"move", "demo", "one", "--gone"}, {"restore", "demo", "--undo"}, {"stop", "demo"}, {"rm", "demo"}, {"move", "demo", "one", "--gone"}} {
		if _, ok := runSite(t, args...); ok && args[0] == "move" {
			return
		}
	}
	t.Fatal("dead disk, good backup, and every command is refused while the machine is on")
}

// 5. One file that was quiet for a minute goes away or changes during the hour of the first pass.
func TestOutageMoveOfBusySite(t *testing.T) {
	for _, do := range []string{"rm", "echo more >>"} {
		t.Run(do, func(t *testing.T) {
			_, src, dst := moveFixture(t)
			write(t, filepath.Join(src, "a"), "a")
			write(t, filepath.Join(src, "upload.tmp"), "x")
			// Model a single concurrent edit. A writer that never stops must
			// leave the source in place rather than produce an inconsistent copy.
			mark := filepath.Join(t.TempDir(), "changed")
			off := delayDocker(t, "--format=posix", "if mkdir "+mark+" 2>/dev/null;then "+do+" "+filepath.Join(src, "upload.tmp")+";fi")
			out, ok := runSite(t, "move", "demo", "three", "--data", dst+":/d0")
			off()
			if !ok {
				t.Fatal("the move stops, and nothing tries again. A backup tries three times:", out)
			}
		})
	}
}

// 6. The first pass is complete. The next one breaks off at its first file.
func TestOutageProgressForgotten(t *testing.T) {
	nw, src, dst := moveFixture(t)
	write(t, filepath.Join(src, "a"), "a")
	for i := range 50 {
		write(t, filepath.Join(src, fmt.Sprintf("big%02d", i)), strings.Repeat("x", 10000))
	}
	j := nw.hosts["two"].lock("demo")
	s := nw.site()
	dest := s
	dest.On, dest.Data = "three", []Folder{{Host: dst, Inside: "/d0"}}
	q := request{Name: "demo", Spec: settings.Encode(dest), Base: settings.Encode(s), Dest: "three"}
	base, e := j.prime(t.Context(), q, s, snapshot{})
	must(t, e)
	j.unlock()
	before := len(base.Folders["host0"])
	off := delayDocker(t, "--format=posix", "echo more >> "+filepath.Join(src, "a"))
	write(t, filepath.Join(src, "a"), "b") // one change, and it changes again while it is sent
	runSite(t, "move", "demo", "three", "--data", dst+":/d0")
	off()
	d := nw.hosts["three"].lock("demo")
	defer d.unlock()
	after := len(d.base(t.Context(), dest, true).Folders["host0"])
	stages, _ := filepath.Glob(filepath.Join(dst, ".lynk-before-*"))
	t.Logf("files known to have arrived: %d, then %d. Stages on the disk: %d", before, after, len(stages))
	if after < before-1 {
		t.Fatal("everything is sent again, beside the copy that is there")
	}
}

// 7. An extended attribute changes and nothing else.
func TestOutageAttributeChange(t *testing.T) {
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	f := filepath.Join(host, "doc")
	write(t, f, "text")
	set := func(v string) { must(t, unix.Setxattr(f, "user.label", []byte(v), 0)) }
	set("one")
	j, s := stackFixture(t, nw, host)
	defer j.unlock()
	_, e := j.backup(t.Context(), s)
	must(t, e)
	set("two")
	_, e = j.backup(t.Context(), s)
	must(t, e)
	must(t, j.restore(t.Context(), s, request{}))
	b := make([]byte, 10)
	n, e := unix.Getxattr(f, "user.label", b)
	must(t, e)
	if string(b[:n]) != "two" {
		t.Fatalf("the attribute was %q at the last backup and is %q", "two", b[:n])
	}
}

func TestOutageGoodBackupCalledDamaged(t *testing.T) {
	for _, kind := range []string{"copied", "older version"} {
		t.Run(kind, func(t *testing.T) {
			nw := setup(t)
			publishFixture(t, nw, "one")
			nw.call(true, "backup", "demo")
			dir := filepath.Join(backupStore(nw, "one"), backups(backupStore(nw, "one"))[0])
			if kind == "copied" {
				must(t, os.Rename(dir, dir+"x"))
				must(t, exec.Command("cp", "-r", dir+"x", dir).Run())
				must(t, os.RemoveAll(dir+"x"))
			} else {
				must(t, os.Remove(filepath.Join(dir, "summary.json")))
			}
			runSite(t, "restore", "demo", "--copy", filepath.Base(dir))
			nw.Stop("two")
			if _, ok := runSite(t, "move", "demo", "one", "--gone", "--copy", filepath.Base(dir), "--skip-damaged"); !ok {
				t.Fatal("every byte of the backup is good, and no command restores it")
			}
		})
	}
}

// 10. The list of set-aside copies is unreadable.
func TestOutageBadIndex(t *testing.T) {
	nw := setup(t)
	publishFixture(t, nw, "one")
	nw.call(true, "backup", "demo")
	write(t, nw.Node["two"].Data("site-copies", "demo.json"), "")
	for _, args := range [][]string{{"restore", "demo"}, {"restore", "demo", "--undo"}, {"clean", "demo"}, {"start", "demo"}, {"backup", "demo"}, {"stop", "demo"}} {
		runSite(t, args...)
		j := nw.hosts["two"].lock("demo")
		j.inspect(t.Context(), nw.site())
		j.unlock()
	}
	j := nw.hosts["two"].lock("demo")
	defer j.unlock()
	if exists(j.path(journal)) {
		t.Fatal("stuck:", j.record().Step, j.st.State, j.st.Text)
	}
}

// 11. One site's folder contains the folder of another site. Restore of the first, then clean.
func TestOutageCleanDeletesOtherSite(t *testing.T) {
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	write(t, filepath.Join(host, "a"), "a")
	other := filepath.Join(host, "photos")
	write(t, filepath.Join(other, "photo"), "old")
	j, s := stackFixture(t, nw, host)
	two := s
	two.Name, two.Port, two.Data = "photos", 8501, []Folder{{Host: other, Inside: "/photos"}}
	_, e := nw.hosts["two"].Save(t.Context(), "test", "site", func(settings.Files) (map[string]string, error) {
		return map[string]string{"sites/photos.yaml": settings.Encode(two)}, nil
	})
	t.Log("LYNK accepts both:", e == nil)
	if e != nil {
		return
	}
	_, e = j.backup(t.Context(), s)
	must(t, e)
	app, e := os.Open(other) // like the container of the second site, which has the folder mounted
	must(t, e)
	defer app.Close()
	must(t, j.restore(t.Context(), s, request{}))
	in := fmt.Sprintf("/proc/self/fd/%d", app.Fd())
	must(t, os.WriteFile(in+"/new-photo", []byte("new"), 0600)) // the second site goes on
	must(t, j.cleanBefore(t.Context(), s))
	if left := findCopies(host, "new-photo"); len(left) == 0 {
		t.Fatal("LOST: clean of one site deleted the live folder of the other")
	}
}

// 12. Measuring a set-aside copy takes longer than show waits: a cold hard disk with 300,000 files.
func TestOutageShowHidesCopies(t *testing.T) {
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	write(t, filepath.Join(host, "a"), "a")
	j, s := stackFixture(t, nw, host)
	must(t, j.volume(t.Context(), host, true, nil, nil, `mkdir -m 700 sub; echo x > sub/x; chown -R 999:999 .`))
	_, e := j.backup(t.Context(), s)
	must(t, e)
	must(t, j.restore(t.Context(), s, request{}))
	must(t, os.MkdirAll(j.dir, 0700))
	j.unlock()
	defer delayDocker(t, "du\\ -sb", "sleep 13")()
	for range 2 {
		out, _ := runSite(t, "show", "demo")
		if strings.Contains(out, "Saved on") {
			return
		}
		time.Sleep(4 * time.Second)
	}
	t.Fatal("show never names the copy that takes the space")
}

// 13. A disk with a set-aside copy is gone for good.
func TestOutageCleanAfterDeadDisk(t *testing.T) {
	nw := setup(t)
	publishFixture(t, nw, "one")
	nw.call(true, "backup", "demo")
	nw.call(true, "restore", "demo")
	file := nw.Node["two"].Data("site-copies", "demo.json")
	var index map[string]savedCopy
	must(t, read(file, &index))
	p := "/mnt/dead/files/.lynk-before-" + time.Now().UTC().Format(stamp)
	index[p] = savedCopy{Machine: "two", Path: p, At: time.Now(), Why: "restore", Mount: "/mnt/dead", Size: 5}
	must(t, node.WriteJSON(file, index))
	runSite(t, "clean", "demo")
	if left, _ := filepath.Glob(nw.Node["two"].Data("sites", "demo", ".lynk-before-*")); len(left) > 0 {
		t.Fatal("clean also refuses the copies on healthy disks, for ever:", left)
	}
}

// 14. --gone has the data in place, but cannot save (hub away, or somebody changed the settings). The next try names another folder.
func TestOutageGoneOtherFolder(t *testing.T) {
	testHelper(t)
	nw := threeMachines(t)
	src, a, b := t.TempDir(), t.TempDir(), t.TempDir()
	write(t, filepath.Join(src, "photo"), "photo")
	j, s := stackFixture(t, nw, src)
	write(t, filepath.Join(j.version(1), "version.json"), `{"n":1}`)
	write(t, filepath.Join(j.version(1), "source", "x"), "x")
	_, e := j.backup(t.Context(), s)
	must(t, e)
	j.unlock()
	nw.Stop("two")
	d := nw.hosts["three"].lock("demo")
	defer func() {
		for _, dir := range []string{a, b} {
			_ = d.volume(context.Background(), dir, true, nil, nil, `find . -mindepth 1 -delete`)
		}
	}()
	dest := s
	dest.On, dest.Data = "three", []Folder{{Host: a, Inside: "/d0"}}
	id := backups(backupStore(nw, "one"))[0]
	e = d.recoverBackup(t.Context(), &dest, request{Name: "demo", Action: "recover", From: "one", Copy: id, Base: "changed by somebody"})
	d.unlock()
	t.Log("first try:", e, "data in place:", exists(filepath.Join(a, "photo")))
	if _, ok := runSite(t, "move", "demo", "three", "--gone", "--data", b+":/d0"); ok && !exists(filepath.Join(b, "photo")) {
		t.Fatal("says recovered, and the site has the empty folder", nw.site().Data[0].Host)
	}
}

// 15. An unreadable journal in the middle of a swap. The message says: check it before starting.
func TestOutageStartsAfterBadJournal(t *testing.T) {
	nw := setup(t)
	publishFixture(t, nw, "one")
	m := nw.hosts["two"]
	j := m.lock("demo")
	must(t, j.stop(t.Context()))
	stage := ".lynk-before-" + time.Now().UTC().Format(stamp)
	must(t, os.MkdirAll(j.path(stage), 0700))
	must(t, os.Rename(j.path("data"), j.path(stage, "old")))
	must(t, os.WriteFile(j.path(journal), nil, 0600))
	j.unlock()
	m.cleanPartials()
	j = m.lock("demo")
	defer j.unlock()
	t.Log(j.st.State, j.st.Text)
	j.inspect(t.Context(), nw.site())
	if j.st.State == "live" {
		t.Fatal("15 seconds later LYNK starts the site itself, without its data")
	}
}

// 16. Two folders are given in the other order.
func TestOutageWrongFolderFoundLate(t *testing.T) {
	testHelper(t)
	nw := threeMachines(t)
	src := []string{t.TempDir(), t.TempDir()}
	dst := []string{t.TempDir(), t.TempDir()}
	write(t, filepath.Join(src[0], "db"), "db")
	write(t, filepath.Join(src[1], "photo"), "photo")
	j, _ := stackFixture(t, nw, src...)
	write(t, filepath.Join(j.version(1), "version.json"), "{}")
	j.tell()
	j.unlock()
	defer func() {
		x := &job{manager: nw.hosts["three"], name: "cleanup", dir: t.TempDir()}
		for _, d := range dst {
			_ = x.volume(context.Background(), d, true, nil, nil, `find . -mindepth 1 -delete`)
		}
	}()
	out, ok := runSite(t, "move", "demo", "three", "--data", dst[1]+":/d1", "--data", dst[0]+":/d0")
	if !ok && len(findCopies(dst[1], "db")) > 0 {
		t.Fatal("found only after everything was sent, to the wrong disks:", out)
	}
}
func TestOutageNewerDataNotNamed(t *testing.T) {
	testHelper(t)
	nw := threeMachines(t)
	src, dst := t.TempDir(), t.TempDir()
	write(t, filepath.Join(src, "photo"), "photo")
	j, s := stackFixture(t, nw, src)
	write(t, filepath.Join(j.version(1), "version.json"), `{"n":1}`)
	write(t, filepath.Join(j.version(1), "source", "x"), "x")
	j.tell()
	_, e := j.backup(t.Context(), s)
	must(t, e)
	j.unlock()
	write(t, filepath.Join(src, "photo"), "newer")
	must(t, os.Rename(src, src+"-away"))
	nw.call(true, "move", "demo", "three", "--gone", "--data", dst+":/d0")
	defer func() {
		x := &job{manager: nw.hosts["three"], name: "cleanup", dir: t.TempDir()}
		_ = x.volume(context.Background(), dst, true, nil, nil, `find . -mindepth 1 -delete`)
	}()
	must(t, os.Rename(src+"-away", src))
	nw.Wait("settings", func() bool { s, e := Get(nw.hosts["two"].Settings(), "demo"); return e == nil && s.On == "three" })
	nw.hosts["two"].stopMoved(t.Context())
	if string(fileBytes(filepath.Join(src, "photo"))) != "newer" {
		t.Fatal("LOST the newer file")
	}
	if out, _ := runSite(t, "show", "demo"); !strings.Contains(out, src) {
		t.Fatal("the newer files are safe in", src, "and nothing says so")
	}
}

// 20. --gone on a site whose disk is missing for a moment, when there is no backup at all.
func TestOutageGoneStopsWithoutBackup(t *testing.T) {
	nw := setup(t)
	publishFixture(t, nw, "one")
	s := nw.site()
	s.WaitFor = []string{"/mnt/family-disk"}
	saveFixture(t, nw.hosts["one"], s)
	nw.Wait("settings", func() bool { s, _ := Get(nw.hosts["two"].Settings(), "demo"); return len(s.WaitFor) > 0 })
	runSite(t, "move", "demo", "one", "--gone")
	if !active(nw.site()) {
		t.Fatal("nothing could be recovered, but the site is stopped now and stays so when the disk is back")
	}
}

// ---- good ----

// Everything that can happen to a file between the two passes. What arrives must be what was there at the stop.
func TestOutageChangesBetweenPasses(t *testing.T) {
	nw, src, dst := moveFixture(t)
	p := func(n string) string { return filepath.Join(src, n) }
	at := time.Now().Add(-time.Hour)
	for _, n := range []string{"same", "inplace", "replaced", "removed", "renamed", "todir", "tolink", "h1", "s1", "mode", "owner", "time", "-rf", "sp ace\nx", "deep/a/b", "deep/a/c", "gone/x/y", "dir2file/z", "dir2link/z", "swapa", "swapb"} {
		write(t, p(n), "1 "+n)
		must(t, os.Chtimes(p(n), at, at))
	}
	must(t, os.Link(p("h1"), p("h2")))
	must(t, os.Symlink("same", p("link")))
	must(t, os.WriteFile(p("sparse"), nil, 0600))
	must(t, os.Truncate(p("sparse"), 50<<20))
	m := nw.hosts["two"]
	j := m.lock("demo")
	s := nw.site()
	dest := s
	dest.On, dest.Data = "three", []Folder{{Host: dst, Inside: "/d0"}}
	_, e := j.prime(t.Context(), request{Name: "demo", Spec: settings.Encode(dest), Base: settings.Encode(s), Dest: "three"}, s, snapshot{})
	must(t, e)
	j.unlock()
	keep := func(n, text string) {
		must(t, os.WriteFile(p(n), []byte(text), 0600))
		must(t, os.Chtimes(p(n), at, at))
	}
	keep("inplace", "2 inplace") // same size and time
	must(t, os.Remove(p("replaced")))
	keep("replaced", "2 replaced")
	must(t, os.Remove(p("removed")))
	must(t, os.Rename(p("renamed"), p("renamed2")))
	must(t, os.Remove(p("todir")))
	write(t, p("todir/in"), "in")
	must(t, os.Remove(p("tolink")))
	must(t, os.Symlink("same", p("tolink")))
	must(t, os.Remove(p("h2"))) // a hard link broken
	keep("h2", "2 h1")
	must(t, os.Link(p("s1"), p("s2"))) // and one made
	must(t, os.Chmod(p("mode"), 0640))
	must(t, os.Chtimes(p("time"), time.Now(), time.Now()))
	must(t, os.RemoveAll(p("gone")))
	must(t, os.RemoveAll(p("dir2file")))
	write(t, p("dir2file"), "f")
	must(t, os.RemoveAll(p("dir2link")))
	must(t, os.Symlink("deep", p("dir2link")))
	must(t, os.Rename(p("swapa"), p("t")))
	must(t, os.Rename(p("swapb"), p("swapa")))
	must(t, os.Rename(p("t"), p("swapb")))
	must(t, os.Chmod(p("deep/a"), 0500))
	x := &job{manager: m, name: "owner", dir: t.TempDir()}
	must(t, x.volume(t.Context(), src, true, nil, nil, `chown 999:998 owner deep; mknod dev c 1 3 2>/dev/null || true; rm -f dev`))
	want := treeSnapshot(t, m, src)
	if out, ok := runSite(t, "move", "demo", "three", "--data", dst+":/d0"); !ok {
		t.Fatal(out)
	}
	if got := treeSnapshot(t, nw.hosts["three"], dst); got != want {
		t.Fatalf("differs.\n%s\n--- was\n%s", got, want)
	}
	left, _ := filepath.Glob(filepath.Join(dst, ".lynk-before-*"))
	t.Log("stages left:", len(left))
}

// A move whose app does not start, then a second one. Is the copy set aside still its own?
func TestOutageSavedCopyFollowsLive(t *testing.T) {
	nw, src, dst := moveFixture(t)
	write(t, filepath.Join(src, "photo"), "photo")
	at := time.Now().Add(-time.Hour)
	must(t, os.Chtimes(filepath.Join(src, "photo"), at, at))
	s := nw.site()
	s.Stopped = time.Time{}
	saveFixture(t, nw.hosts["two"], s) // active, but its version has no source: the start fails on both machines
	_, ok := runSite(t, "move", "demo", "three", "--data", dst+":/d0")
	t.Log("moved:", ok)
	s = nw.site()
	s.Stopped = time.Now()
	saveFixture(t, nw.hosts["two"], s)
	nw.call(true, "move", "demo", "three", "--data", dst+":/d0")
	live := filepath.Join(dst, "photo")
	a, e := os.Stat(live)
	must(t, e)
	for _, c := range findCopies(dst, "photo") {
		b, _ := os.Stat(c)
		if c != live && os.SameFile(a, b) {
			t.Fatal("a listed copy is the same file as the live one, so each change in place changes both:", c)
		}
	}
}

func TestSalvageUnreadableSource(t *testing.T) {
	for _, action := range []string{"backup", "move", "gone"} {
		t.Run(action, func(t *testing.T) {
			n := setup(t)
			_, data := publishFixture(t, n, "one")
			n.call(true, "backup", "demo")
			path := filepath.Join(data, "broken")
			write(t, path, "broken")
			must(t, os.Chmod(path, 0))
			if _, e := os.ReadFile(path); e == nil {
				t.Skip("can read mode 000")
			}
			if action == "gone" {
				n.call(false, "move", "demo", "one", "--gone")
				return
			}
			args := []string{action, "demo"}
			if action == "move" {
				args = append(args, "one")
			}
			if out := n.call(false, args...); !strings.Contains(out, path) || !strings.Contains(out, "--skip-damaged") {
				t.Fatal("missing recovery advice", out)
			}
			out := n.call(true, append(args, "--skip-damaged")...)
			if !strings.Contains(out, path) {
				t.Fatal("did not name omitted file", out)
			}
		})
	}
}

func TestDataOverlapAfterLinkChange(t *testing.T) {
	n := setup(t)
	root := t.TempDir()
	live := filepath.Join(root, "live")
	other := filepath.Join(root, "other")
	link := filepath.Join(root, "current")
	must(t, os.MkdirAll(live, 0700))
	must(t, os.MkdirAll(other, 0700))
	must(t, os.Symlink(other, link))
	j, s := stackFixture(t, n, live)
	defer j.unlock()
	second := s
	second.Name, second.Port, second.Data = "photos", 8502, []Folder{{Host: link, Inside: "/photos"}}
	_, e := j.Save(t.Context(), "test", "site", func(settings.Files) (map[string]string, error) {
		return map[string]string{"sites/photos.yaml": settings.Encode(second)}, nil
	})
	must(t, e)
	stage := ".lynk-before-" + time.Now().UTC().Format(stamp)
	file := filepath.Join(live, stage, "old", "photo")
	write(t, file, "new")
	must(t, j.remember(restoreRecord{Stage: stage, Folders: []string{live}, Step: "swapped"}))
	must(t, os.Remove(link))
	must(t, os.Symlink(filepath.Dir(file), link))
	for _, op := range []func() error{
		func() error { return j.cleanSaved(t.Context()) },
		func() error { return j.restore(t.Context(), s, request{}) },
	} {
		if e = op(); e == nil || !strings.Contains(e.Error(), "photos") {
			t.Fatalf("other site's folder was not protected: %v", e)
		}
		if string(fileBytes(file)) != "new" {
			t.Fatal("other site's data changed")
		}
	}
}

func TestDiskSecondBreakForgets(t *testing.T) {
	nw, src, dst := moveFixture(t)
	const n = 100
	for i := range n {
		write(t, filepath.Join(src, fmt.Sprintf("f%03d", i)), strings.Repeat("x", 20000))
	}
	j := nw.hosts["two"].lock("demo")
	s := nw.site()
	dest := s
	dest.On, dest.Data = "three", []Folder{{Host: dst, Inside: "/d0"}}
	d := nw.hosts["three"].lock("demo")
	var have []int
	for _, upto := range []int{10, 30, 50, 70, 95} { // the line breaks after so many files
		base := d.base(t.Context(), dest, true)
		body, e := j.stream(context.WithValue(t.Context(), movePass{}, true), s, base, true)
		must(t, e)
		skip := len(base.Folders["host0"])
		head := new(bytes.Buffer)
		must(t, func() error { // the manifest is one line, then 20,000 bytes and headers for each file
			b := make([]byte, 1)
			for {
				if _, e := io.ReadFull(body, b); e != nil {
					return e
				}
				head.WriteByte(b[0])
				if b[0] == '\n' {
					return nil
				}
			}
		}())
		d.receiving, d.priming, d.prev = true, true, d.base(t.Context(), dest, false)
		must(t, os.MkdirAll(d.dir, 0700))
		tmp, e := os.MkdirTemp(d.dir, ".move-")
		must(t, e)
		e = d.receiveData(t.Context(), dest, io.MultiReader(head, io.LimitReader(body, int64(upto-skip)*22016)), tmp, true)
		body.Close()
		must(t, os.RemoveAll(tmp))
		if e == nil {
			t.Fatal("not cut")
		}
		have = append(have, len(d.base(t.Context(), dest, true).Folders["host0"]))
		stages, _ := filepath.Glob(filepath.Join(dst, ".lynk-before-*"))
		if len(stages) != 1 || have[len(have)-1] < upto-3 {
			t.Fatalf("after %d files: kept %v, stages %d", upto, have, len(stages))
		}
	}
	d.unlock()
	j.unlock()
	t.Log("files kept after each interruption:", have)
	if !slices.IsSorted(have) || have[4] < 90 {
		t.Fatalf("lost progress moving %d files: %v", n, have)
	}
}

// 2. The destination dies in the second try. What had arrived is neither used again nor removed, and takes its space.
func TestDiskOrphanStage(t *testing.T) {
	nw, src, dst := moveFixture(t)
	for i := range 20 {
		write(t, filepath.Join(src, fmt.Sprintf("f%02d", i)), strings.Repeat("x", 20000))
	}
	j := nw.hosts["two"].lock("demo")
	s := nw.site()
	dest := s
	dest.On, dest.Data = "three", []Folder{{Host: dst, Inside: "/d0"}}
	q := request{Name: "demo", Spec: settings.Encode(dest), Base: settings.Encode(s), Dest: "three"}
	_, e := j.prime(t.Context(), q, s, snapshot{})
	must(t, e)
	j.unlock()
	for i := range 20 {
		write(t, filepath.Join(src, fmt.Sprintf("g%02d", i)), strings.Repeat("y", 20000))
	}
	// what a killed daemon leaves in the second pass: journal "staged", a stage with files, "next" on the way
	d := nw.hosts["three"].lock("demo")
	stage := ".lynk-before-" + time.Now().UTC().Format(stamp)
	must(t, os.MkdirAll(d.dir, 0700))
	must(t, d.mark(restoreRecord{Stage: stage, Folders: []string{dst}, Move: true}, "staged"))
	must(t, d.volume(t.Context(), dst, true, nil, nil, `mkdir "$1" "$1/new" "$1/old"; head -c 400000 /dev/zero > "$1/new/g00"`, "x", stage))
	d.unlock()
	out, ok := runSite(t, "move", "demo", "three", "--data", dst+":/d0")
	if !ok {
		t.Fatal(out)
	}
	left, _ := filepath.Glob(filepath.Join(dst, ".lynk-before-*"))
	show, _ := runSite(t, "show", "demo")
	t.Log("left on the new disk:", left, "show names it:", len(left) > 0 && strings.Contains(show, left[0]))
	if len(left) > 0 {
		t.Fatal("the unfinished copy stays beside the finished one until somebody runs site clean")
	}
}

// 3. --gone on a healthy machine. One temporary file goes away while LYNK reads all others.
func TestDiskGoneOnHealthyBusyMachine(t *testing.T) {
	nw, src, dst := moveFixture(t)
	write(t, filepath.Join(src, "photo"), "old photo")
	j := nw.hosts["two"].lock("demo")
	s := nw.site()
	must(t, os.MkdirAll(filepath.Join(j.version(1), "source"), 0700))
	write(t, filepath.Join(j.version(1), "version.json"), `{"n":1}`)
	_, e := j.backup(t.Context(), s)
	must(t, e)
	j.unlock()
	write(t, filepath.Join(src, "photo"), "new photo")
	write(t, filepath.Join(src, "tmp/ibtmp"), "x")
	_, refused := runSite(t, "move", "demo", "three", "--gone", "--data", dst+":/d0")
	if refused {
		t.Fatal("a healthy machine was not noticed at all")
	}
	off := delayDocker(t, "xargs\\ -0\\ -r", "rm -f "+filepath.Join(src, "tmp/ibtmp"))
	out, moved := runSite(t, "move", "demo", "three", "--gone", "--data", dst+":/d0")
	off()
	if moved {
		t.Fatalf("machine two and its disk are healthy, and the site now runs on %s with %q. %s", nw.site().On, fileBytes(filepath.Join(dst, "photo")), out)
	}
}

// 4. How much --gone reads before it refuses, or before it believes that the disk is broken.
func TestDiskGoneReadsWholeDisk(t *testing.T) {
	nw, src, dst := moveFixture(t)
	for i := range 40 {
		write(t, filepath.Join(src, fmt.Sprintf("f%02d", i)), strings.Repeat("x", 1000))
	}
	j := nw.hosts["two"].lock("demo")
	must(t, os.MkdirAll(filepath.Join(j.version(1), "source"), 0700))
	write(t, filepath.Join(j.version(1), "version.json"), `{"n":1}`)
	_, e := j.backup(t.Context(), nw.site())
	must(t, e)
	j.unlock()
	names := filepath.Join(t.TempDir(), "names")
	real, e := exec.LookPath("docker")
	must(t, e)
	off := delayDocker(t, "xargs\\ -0\\ -r", "tee "+names+" | "+real+` "$@"; exit $?`)
	at := time.Now()
	out, _ := runSite(t, "move", "demo", "three", "--gone", "--data", dst+":/d0")
	off()
	n := bytes.Count(fileBytes(names), []byte{0})
	t.Logf("%d files read in %s: %s", n, time.Since(at).Round(time.Millisecond), out)
	if n > 1 {
		t.Fatal("every file is read before the machine says that it is healthy")
	}
}

// 5. A folder on the failing disk cannot be listed. Until it is unmounted or the machine is off, every way out is refused.
func TestDiskUnlistableFolder(t *testing.T) {
	nw, src, dst := moveFixture(t)
	write(t, filepath.Join(src, "photo"), "photo")
	j := nw.hosts["two"].lock("demo")
	must(t, os.MkdirAll(filepath.Join(j.version(1), "source"), 0700))
	write(t, filepath.Join(j.version(1), "version.json"), `{"n":1}`)
	_, e := j.backup(t.Context(), nw.site())
	must(t, e)
	j.unlock()
	// Desktop lists explicit names with find -files0-from instead of find .
	defer delayDocker(t, src+"*find\\ *\\ -printf", `echo "find: ./blocks: Input/output error" >&2; exit 1`)()
	nw.call(false, "backup", "demo", "--skip-damaged")
	nw.call(false, "move", "demo", "three", "--skip-damaged", "--data", dst+":/d0")
	if _, ok := runSite(t, "move", "demo", "three", "--gone", "--data", dst+":/d0"); !ok {
		t.Fatal("the backup is good, the disk is broken, and --gone is refused")
	}
}

// 6. After an unreadable journal the owner restores the backup. The site is live. Does LYNK look after it again?
func TestDiskNoBackupsAfterBadJournal(t *testing.T) {
	for _, how := range []string{"restore", "publish"} {
		t.Run(how, func(t *testing.T) {
			nw := setup(t)
			dir, _ := publishFixture(t, nw, "one")
			nw.call(true, "backup", "demo")
			nw.call(true, "set", "demo", "--when", "* * * * *")
			m := nw.hosts["two"]
			j := m.lock("demo")
			must(t, os.WriteFile(j.path(journal), nil, 0600))
			j.unlock()
			m.cleanPartials()
			args := []string{how, "demo"}
			if how == "publish" {
				args = append(args, dir)
			}
			runSite(t, args...)
			before := len(backups(backupStore(nw, "one")))
			j = m.lock("demo")
			j.st.NextBackup = time.Now().Add(-time.Minute)
			j.st.LastBackup = time.Now().Add(-time.Hour)
			checked := j.st.Checked
			j.inspect(t.Context(), nw.site())
			j.unlock()
			after := len(backups(backupStore(nw, "one")))
			t.Log("site:", j.st.State, " looked at:", j.st.Checked != checked, " backups before and after the time for one:", before, after)
			if j.st.State == "live" && after == before {
				t.Fatal("the site is live, and LYNK never again makes a scheduled backup, checks its health or its disk, and says nothing")
			}
		})
	}
}

// 7. "Check it before starting", and then any small change of settings starts it.
func TestDiskSetStartsUncheckedData(t *testing.T) {
	nw := setup(t)
	publishFixture(t, nw, "one")
	m := nw.hosts["two"]
	j := m.lock("demo")
	stage := ".lynk-before-" + time.Now().UTC().Format(stamp)
	must(t, j.stop(t.Context()))
	must(t, os.MkdirAll(j.path(stage), 0700))
	must(t, os.Rename(j.path("data"), j.path(stage, "old")))
	must(t, os.WriteFile(j.path(journal), nil, 0600))
	j.unlock()
	m.cleanPartials()
	runSite(t, "set", "demo", "--copies", "5")
	j = m.lock("demo")
	defer j.unlock()
	if j.live.Version != 0 {
		t.Fatal("a change of the number of copies started the site without its data")
	}
}

// 8. After a normal, successful move: does the owner see the old data, and can the site come back?
func TestDiskAfterNormalMove(t *testing.T) {
	nw, src, dst := moveFixture(t)
	write(t, filepath.Join(src, "photo"), "photo")
	nw.call(true, "move", "demo", "three", "--data", dst+":/d0")
	t.Log("old data still on two:", exists(filepath.Join(src, "photo")))
	out, _ := runSite(t, "show", "demo")
	named := strings.Contains(out, src)
	write(t, filepath.Join(dst, "photo"), "newer")
	back, ok := runSite(t, "move", "demo", "two", "--data", src+":/d0")
	t.Log("moves back over the old data:", ok, "old photo:", string(fileBytes(filepath.Join(src, "photo"))))
	runSite(t, "clean", "demo", "--on", "two")
	t.Log("after clean on two:", exists(filepath.Join(src, "photo")))
	if !named || !ok || string(fileBytes(filepath.Join(src, "photo"))) != "newer" {
		t.Fatal("missing data or move back failed:", back)
	}
}

// 9. The dead machine returns with newer data. Then the site is removed and published there again.
func TestDiskReturnedDataAdopted(t *testing.T) {
	nw := setup(t)
	dir, data := publishFixture(t, nw, "one")
	nw.call(true, "backup", "demo")
	write(t, filepath.Join(data, "photo"), "newer on two")
	nw.Stop("two")
	nw.call(true, "move", "demo", "one", "--gone")
	write(t, nw.Node["one"].Data("sites", "demo", "data", "photo"), "newest on one")
	startHost(nw, "two")
	nw.Wait("settings", func() bool { s, e := Get(nw.hosts["two"].Settings(), "demo"); return e == nil && s.On == "one" })
	nw.hosts["two"].stopMoved(t.Context())
	out, _ := runSite(t, "show", "demo")
	named := strings.Contains(out, data)
	nw.call(true, "rm", "demo")
	nw.call(true, "publish", "demo", dir, "--on", "two")
	if exists(data + "/photo") {
		t.Fatal("new site adopted old data")
	}
	t.Logf("a new site of that name on two has the data %q", fileBytes(data+"/photo"))
	if !named {
		t.Fatal("show does not name the newer data on the machine that came back")
	}
}

// 10. Kill the swap before every single command (mv, tar, mkdir, touch, rm, sync, mktemp, find), then the undo before every
// command, then let the undo finish. Contents, owners and modes must be those from before. All in one container.
func TestDiskUndoAfterEveryCommand(t *testing.T) {
	if os.Getenv("LYNK_CUT_PAIRS") == "" {
		t.Skip("set LYNK_CUT_PAIRS")
	}
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	j, _ := stackFixture(t, nw, host)
	defer j.unlock()
	stage := ".lynk-before-20260101T000000.000000000Z"
	const driver = `
 swap=$1; undo=$2; stage=$3; part=$4
 cut='tick(){ k=$(cat "$stage/cnt" 2>/dev/null || echo 0); test "$k" -ge "$CUT" && { echo "$*" > "$stage/at"; exit 137; }; echo $((k+1)) > "$stage/cnt"; }
 for c in mv tar mkdir touch rm sync mktemp find;do eval "$c(){ tick $c \"\$@\"; command $c \"\$@\"; }";done
 stage=$1
 '
 # find runs mv by itself; sync is made cheap, it only orders writes
 cut=$cut'
 sync(){ tick sync; }
 '
 tree(){ find . -path "./$stage" -prune -o -printf '%P %y %m %U:%G\n' | sort; find . -path "./$stage" -prune -o -type f -print0 | sort -z | xargs -0 cat; }
 fresh(){ rm -rf /work/t; mkdir /work/t; cd /work/t
  mkdir -p app/cache app/lib/deep plain; echo cur > a; echo cur > .hidden; echo cur > app/f1; echo cur > app/f2; echo cur > app/lib/deep/x; echo child > app/cache/c; echo cur > plain/p
  chown -R 999:999 app; chmod 750 app; chown 7:7 plain; chown 5:5 .; chmod 711 .
  mkdir "$stage" "$stage/new" "$stage/old"; ( cd "$stage/new"; mkdir -p app/lib plain; echo new > a; echo new > app/f1; echo new > app/f3; echo new > app/lib/y; chown -R 998:998 app; chmod 700 app; chown 4:4 .; )
  tar --no-recursion -C "$stage/new" -cf /work/root.tar .; }
 fresh; want=$(tree); bad=0; n=0
 for s in $(seq 0 200);do
  for u in 0 1 2 3 5 7 9 11 13 15 17 19 21 23 25 27 30 34 38 999;do
   test $(((s*31+u)%4)) = $part || continue
   fresh; n=$((n+1))
   done=yes
   CUT=$s sh -ec "$cut$swap" restore "$stage" "--xattrs --acls" app/cache < /work/root.tar >/dev/null 2>&1 || done=no
   sat=$(cat "$stage/at" 2>/dev/null || echo end); rm -f "$stage/cnt" "$stage/at"
   CUT=$u sh -ec "$cut$undo" restore "$stage" "--xattrs --acls" app/cache >/dev/null 2>&1 || true
   uat=$(cat "$stage/at" 2>/dev/null || echo end); rm -f "$stage/cnt" "$stage/at"
   CUT=99999 sh -ec "$cut$undo" restore "$stage" "--xattrs --acls" app/cache >/dev/null 2>/work/err || echo "undo fails: swap cut $s ($sat), undo cut $u ($uat): $(cat /work/err)"
   rm -f "$stage/cnt"
   got=$(tree)
   if test "$got" != "$want";then bad=$((bad+1)); test $bad -gt 6 || { echo "WRONG swap cut $s ($sat), undo cut $u ($uat)"; printf '%s\n' "$want" > /work/w; printf '%s\n' "$got" > /work/g; diff /work/w /work/g || true; }; fi
  done
  test "$done" = no || test $s -lt 32 || break
 done
 echo "tried $n pairs, wrong $bad, last swap cut $s"
 `
	var wg sync.WaitGroup
	outs := make([]string, 4)
	for p := range 4 {
		dir := filepath.Join(host, fmt.Sprint(p))
		must(t, os.MkdirAll(dir, 0755))
		wg.Go(func() {
			var b bytes.Buffer
			e := j.volume(t.Context(), dir, false, nil, &b, "true")
			x := &job{manager: j.manager, name: "undo" + fmt.Sprint(p), dir: t.TempDir()}
			e = x.volume(t.Context(), dir, true, nil, &b, driver, "driver", swapScript, undoScript, stage, fmt.Sprint(p))
			outs[p] = b.String() + fmt.Sprint(e)
		})
	}
	wg.Wait()
	for _, o := range outs {
		t.Log(o)
		if !strings.Contains(o, "wrong 0") || strings.Contains(o, "undo fails") {
			t.Fail()
		}
	}
}

// 11. The app does not start on the new machine, and the owner tries again. The files are copied once more on the same disk.
func TestDiskSecondCopyWithoutSpaceCheck(t *testing.T) {
	nw, src, dst := moveFixture(t)
	write(t, filepath.Join(src, "photos"), strings.Repeat("p", 5<<20))
	s := nw.site()
	s.Stopped = time.Time{}
	saveFixture(t, nw.hosts["two"], s) // its version has no source: the start fails
	_, ok := runSite(t, "move", "demo", "three", "--data", dst+":/d0")
	t.Log("moved:", ok)
	s = nw.site()
	s.Stopped = time.Now()
	saveFixture(t, nw.hosts["two"], s)
	off := delayDocker(t, "--output=avail", "echo 1000000; exit 0") // 1 MB is free
	out, ok := runSite(t, "move", "demo", "three", "--data", dst+":/d0")
	off()
	var size int64
	for _, p := range findCopies(dst, "photos") {
		i, _ := os.Stat(p)
		size += i.Size()
	}
	if ok {
		t.Fatalf("1 MB was free, LYNK copied 5 MB beside the 5 MB that were there (now %d bytes), and never asked for space: %s", size, out)
	}
}

// 12. A second failed try has to delete its stage. On a hard disk that takes longer than the three seconds the sender waits.
func TestDiskThirdTryAfterSlowCleanup(t *testing.T) {
	_, src, dst := moveFixture(t)
	write(t, filepath.Join(src, "a"), "a")
	write(t, filepath.Join(src, "tmp1"), "x")
	write(t, filepath.Join(src, "tmp2"), "x")
	count := filepath.Join(t.TempDir(), "count")
	real, _ := exec.LookPath("docker")
	// a temporary file goes away in the first try and one in the second; the third is quiet, and "cleanup" is slow
	do := `echo x >> ` + count + `; rm -f ` + filepath.Join(src, "tmp") + `$(wc -l < ` + count + `)`
	off := delayDocker(t, "--format=posix\\ --sparse", do)
	off2 := delayDocker(t, "cleanup\\ .lynk", "sleep 6; "+real+` "$@"; exit $?`)
	out, ok := runSite(t, "move", "demo", "three", "--data", dst+":/d0")
	off2()
	off()
	if !ok {
		t.Fatal("the third try would have worked:", out)
	}
}

// 13. A stack whose Compose file names the folders itself, as Seafile's does. It moves to a machine with another disk path.
func TestDiskGoneIntoOwnedFolderRootless(t *testing.T) {
	nw, src, dst := moveFixture(t)
	write(t, filepath.Join(src, "photo"), "photo")
	j := nw.hosts["two"].lock("demo")
	must(t, os.MkdirAll(filepath.Join(j.version(1), "source"), 0700))
	write(t, filepath.Join(j.version(1), "version.json"), `{"n":1}`)
	_, e := j.backup(t.Context(), nw.site())
	must(t, e)
	must(t, j.volume(t.Context(), dst, true, nil, nil, `chown 999:999 .; chmod 755 .`))
	j.unlock()
	nw.Stop("two")
	if out, ok := runSite(t, "move", "demo", "three", "--gone", "--data", dst+":/d0"); !ok {
		t.Fatal("LYNK cannot open its own download folder:", out)
	}
}

func TestDiskScanWhileChecking(t *testing.T) {
	testHelper(t)
	n := setup(t)
	dir := t.TempDir()
	j, s := stackFixture(t, n, dir)
	defer j.unlock()
	must(t, os.MkdirAll(filepath.Join(j.version(1), "source"), 0700))
	write(t, filepath.Join(j.version(1), "version.json"), `{"n":1}`)
	write(t, filepath.Join(dir, "transient"), "gone")
	write(t, filepath.Join(dir, "data"), "good")
	marker := filepath.Join(t.TempDir(), "started")
	off := delayDocker(t, "xargs\\ -0\\ -r", "rm -f "+filepath.Join(dir, "transient")+"; touch "+marker+"; sleep 1")
	done := make(chan error, 1)
	go func() {
		bad, e := j.scan(t.Context(), s)
		if e == nil && len(bad) != 0 {
			e = fmt.Errorf("vanished file counted as damage: %v", bad)
		}
		done <- e
	}()
	n.Wait("disk read", func() bool { return exists(marker) })
	m := n.hosts["two"]
	m.mu.Lock()
	st := m.told["demo"]
	m.mu.Unlock()
	check := m.lock("demo")
	if check == nil || st.Progress == nil || st.Progress.Action != "Checking files" {
		t.Error("scan blocked site checks or lost its progress")
	}
	if check != nil {
		check.unlock()
	}
	must(t, <-done)
	off()
	if j.st.DiskError {
		t.Fatal("missing file reported as a disk failure")
	}
	off = delayDocker(t, "xargs\\ -0\\ -r", "printf e; exit 0")
	bad, e := j.scan(t.Context(), s)
	off()
	must(t, e)
	if !j.st.DiskError || !bad[filepath.Join(dir, "data")] {
		t.Fatal("disk failure was not recorded")
	}
	_, e = j.backup(t.Context(), s)
	must(t, e)
	if j.st.DiskError {
		t.Fatal("complete backup did not clear disk failure")
	}
}
func TestReturnRefusesSameSizeEdit(t *testing.T) {
	n, src, dst := moveFixture(t)
	p := filepath.Join(src, "photo")
	write(t, p, "photo")
	n.call(true, "move", "demo", "three", "--data", dst+":/d0")
	st, e := os.Stat(p)
	must(t, e)
	must(t, os.WriteFile(p, []byte("other"), 0600))
	must(t, os.Chtimes(p, st.ModTime(), st.ModTime()))
	j := n.hosts["two"].lock("demo")
	if j.returning(t.Context(), src) {
		t.Error("accepted changed file with original mtime")
	}
	j.unlock()
	n.call(false, "move", "demo", "two", "--data", src+":/d0")
	if string(fileBytes(p)) != "other" {
		t.Fatal("changed file overwritten")
	}
}

func diskStackName() string { return "test-" + strings.ToLower(rand.Text()[:10]) }
func diskStack(name, dir string) string {
	return `services:
  web:
    image: alpine:latest
    labels: &labels {lynk-test: lynk-` + name + `}
    ports: ['80']
    stop_grace_period: 1s
    volumes: ['` + dir + `:/shared']
    command: [sh, -c, 'test -e /shared/library || echo FRESH > /shared/library; ` + serveAfter + `']
`
}

const diskNetwork = `networks:
  default:
    labels: *labels
`

func TestSiteEmptyDisk(t *testing.T) {
	testHelper(t)
	nw := threeMachines(t)
	name, dir, disk := diskStackName(), t.TempDir(), t.TempDir()
	data := filepath.Join(disk, "data")
	write(t, filepath.Join(data, "library"), "the family's library")
	write(t, filepath.Join(dir, "compose.yaml"), diskStack(name, data)+diskNetwork)
	cleanupStack(t, nw, name)
	nw.call(true, "publish", name, dir, "--on", "two", "--data", data+":/shared", "--to", "one", "--copies", "2")
	nw.call(true, "backup", name)
	m := nw.hosts["two"]
	look := func() State {
		j := m.lock(name)
		defer j.unlock()
		s, e := Get(m.Settings(), name)
		must(t, e)
		j.inspect(t.Context(), s)
		return j.st
	}
	must(t, os.Rename(data, filepath.Join(disk, "dead")))
	st := look()
	t.Log("disk gone:", st.State, st.Text)
	must(t, os.Mkdir(data, 0755))
	for range 3 {
		st = look()
	}
	got := strings.TrimSpace(string(fileBytes(filepath.Join(data, "library"))))
	t.Logf("empty disk there: %s %q, the library is %q", st.State, st.Text, got)
	nw.call(false, "backup", name)
	_, ok := runSite(t, "restore", name)
	restored := strings.TrimSpace(string(fileBytes(filepath.Join(data, "library"))))
	t.Logf("restore: %v, the library is %q", ok, restored)
	nw.call(true, "backup", name)
	store := nw.Node["one"].Data("site-backups", name)
	var good int
	for _, id := range backups(store) {
		var snap snapshot
		must(t, readManifest(filepath.Join(store, id), &snap))
		for _, v := range snap.Folders["host0"] {
			if v.Path == "library" && v.Size == int64(len("the family's library")) {
				good++
			}
		}
	}
	t.Log("backups with the family's library left:", good, "of", len(backups(store)))
	nw.call(true, "clean", name, "--on", "two")
	if got != "" || !ok || restored != "the family's library" || good != 2 || st.State != "waiting" || !strings.Contains(st.Text, "empty") {
		t.Fatalf("the app started by itself on the empty folder. restore gave back %q, and %d good backups are left", restored, good)
	}
}

func TestSiteTwoFoldersOnePath(t *testing.T) {
	for _, both := range []bool{false, true} {
		t.Run(fmt.Sprint("both folders named:", both), func(t *testing.T) {
			testHelper(t)
			nw := threeMachines(t)
			name, dir, web, docs := diskStackName(), t.TempDir(), t.TempDir(), t.TempDir()
			write(t, filepath.Join(web, "library"), "family")
			write(t, filepath.Join(docs, "documents"), "documents")
			write(t, filepath.Join(dir, "compose.yaml"), diskStack(name, web)+`  docs:
    image: alpine:latest
    labels: *labels
    init: true
    stop_grace_period: 1s
    volumes: ['`+docs+`:/shared']
    command: [sh, -c, 'ls /shared > /shared/written-by-docs; exec sleep 600']
`+diskNetwork)
			cleanupStack(t, nw, name)
			args := []string{"publish", name, dir, "--on", "two", "--service", "web", "--data", web + ":/shared"}
			if both {
				args = append(args, "--data", docs+":/shared")
			}
			out, ok := runSite(t, args...)
			time.Sleep(time.Second)
			if both != ok {
				t.Fatal("a stack that names every folder exactly as Compose does is refused:", out)
			}
			if both {
				nextWeb, nextDocs := t.TempDir(), t.TempDir()
				nw.call(true, "move", name, "three", "--data", nextWeb+":/shared", "--data", nextDocs+":/shared")
				nw.call(true, "publish", name, dir)
				if !exists(nextDocs+"/written-by-docs") || exists(nextWeb+"/written-by-docs") {
					t.Fatal("move mixed the service folders")
				}
			}
			if exists(filepath.Join(web, "written-by-docs")) {
				t.Fatalf("published: %v. The service docs works in the folder of web, and sees %q instead of its documents. Nobody was asked for %s", ok, fileBytes(filepath.Join(web, "written-by-docs")), docs)
			}
		})
	}
}

// 2. The folder after --data is not the one in Compose: here the parent.
func TestSiteOtherFolderThanCompose(t *testing.T) {
	testHelper(t)
	nw := threeMachines(t)
	name, dir, disk := diskStackName(), t.TempDir(), t.TempDir()
	right := filepath.Join(disk, "seafile-data")
	write(t, filepath.Join(right, "library"), "family")
	write(t, filepath.Join(dir, "compose.yaml"), diskStack(name, right)+diskNetwork)
	cleanupStack(t, nw, name)
	out, ok := runSite(t, "publish", name, dir, "--on", "two", "--data", disk+":/shared")
	if ok || !strings.Contains(out, right) || !strings.Contains(out, disk+":") && !strings.Contains(out, "gives "+disk) {
		t.Fatalf("Compose says %s, --data says %s. The app started on the wrong folder and made a new library there (%q). Said: %v", right, disk, strings.TrimSpace(string(fileBytes(filepath.Join(disk, "library")))), strings.Contains(out, right))
	}
}

func TestSiteReturnedMachineBacksUp(t *testing.T) {
	for _, hub := range []bool{true, false} {
		t.Run(fmt.Sprint("hub reachable:", hub), func(t *testing.T) {
			nw := fourPeers(t)
			_, data := publishFixture(t, nw, "three")
			nw.call(true, "set", "demo", "--when", "0 3 * * *")
			nw.call(true, "backup", "demo")
			j := nw.hosts["two"].lock("demo")
			j.st.Schedule = nw.hosts["two"].Settings().Network().Zone + " 0 3 * * *"
			j.st.NextBackup = time.Now().Add(-time.Minute) // three o'clock went by while it was off
			j.st.LastBackup = time.Now().Add(-24 * time.Hour)
			j.tell()
			j.unlock()
			write(t, filepath.Join(data, "photo"), "old data of two")
			nw.Stop("two")
			nw.call(true, "move", "demo", "four", "--gone")
			write(t, nw.Node["four"].Data("sites", "demo", "data", "photo"), "the family's new data")
			nw.call(true, "backup", "demo")
			store := backupStore(nw, "three")
			n := len(backups(store))
			if !hub {
				nw.Stop("one")
			}
			nw.Start("two", func(x *node.Daemon) { Start(x) })
			time.Sleep(6 * time.Second)
			ids := backups(store)
			var snap snapshot
			must(t, readManifest(filepath.Join(store, ids[len(ids)-1]), &snap))
			var newest string
			for _, v := range snap.Folders["data"] {
				if v.Path == "photo" {
					newest = string(fileBytes(recordPath(filepath.Join(store, ids[len(ids)-1], "data"), "", "photo")))
				}
			}
			if len(ids) > n && strings.Contains(newest, "old data of two") {
				t.Fatal("the machine that was replaced has put its old data on top of the backups. A restore takes it as the newest")
			}
		})
	}
}

func closeDataFolder(t *testing.T, m *manager, dir string) {
	t.Helper()
	x := &job{manager: m, name: "closed", dir: t.TempDir()}
	must(t, x.volume(t.Context(), dir, true, nil, nil, `chown -R 999:999 .; chmod 700 .`))
	t.Cleanup(func() {
		_ = x.volume(context.Background(), dir, true, nil, nil, `chown 0:0 .; chmod 755 .; find . -mindepth 1 -delete`)
	})
}
func savedPhotos(t *testing.T, m *manager, dir string) string {
	t.Helper()
	x := &job{manager: m, name: "list", dir: t.TempDir()}
	var b bytes.Buffer
	must(t, x.volume(t.Context(), dir, false, nil, &b, `find . -mindepth 1 -name 'photo*' | sort`))
	return strings.TrimSpace(b.String())
}

// 10. There and back with a folder that only the database may enter. The old data is set aside. Does LYNK still know it?
func TestSiteForgetsCopyInClosedFolder(t *testing.T) {
	nw, src, dst := moveFixture(t)
	write(t, filepath.Join(src, "photo"), "old")
	two := nw.hosts["two"]
	closeDataFolder(t, two, src)
	nw.call(true, "move", "demo", "three", "--data", dst+":/d0")
	x := &job{manager: nw.hosts["three"], name: "edit", dir: t.TempDir()}
	must(t, x.volume(t.Context(), dst, true, nil, nil, `echo new > photo`))
	nw.call(true, "move", "demo", "two", "--data", src+":/d0")
	before := savedPhotos(t, two, src)
	out, _ := runSite(t, "show", "demo")
	named := strings.Contains(out, "Saved on two  "+src+"/.lynk-before-")
	said, ok := runSite(t, "clean", "demo", "--on", "two")
	after := savedPhotos(t, two, src)
	t.Logf("in the folder before clean: %q, after: %q", before, after)
	if !ok || !named || strings.Contains(after, ".lynk-before-") {
		t.Fatalf("listed under saved copies: %v. clean: %v %q, and the full old copy is still there: %v", named, ok, strings.TrimSpace(said), strings.Contains(after, ".lynk-before-"))
	}
}

// 11. The same kind of folder, and a restore that has to leave out one damaged file.
func TestSiteSkipDamagedIntoClosedFolder(t *testing.T) {
	nw, src, _ := moveFixture(t)
	write(t, filepath.Join(src, "photo"), "photo")
	write(t, filepath.Join(src, "bad"), "bad")
	two := nw.hosts["two"]
	closeDataFolder(t, two, src)
	j := two.lock("demo")
	_, e := j.backup(t.Context(), nw.site())
	must(t, e)
	j.unlock()
	store := backupStore(nw, "one")
	must(t, os.WriteFile(recordPath(filepath.Join(store, backups(store)[0], "host0"), "", "bad"), []byte("x"), 0600))
	_, plain := runSite(t, "restore", "demo")
	out, ok := runSite(t, "restore", "demo", "--skip-damaged")
	if plain || !ok || !strings.Contains(savedPhotos(t, two, src), "./photo") {
		t.Fatal("neither restore nor restore --skip-damaged works:", out)
	}
}

func fourPeers(t *testing.T) *network {
	nw := &network{testnet.New(t, "one", "two", "three", "four"), t, map[string]*manager{}}
	old := reportTrouble
	reportTrouble = func(context.Context, *node.Node, notify.Trouble) error { return nil }
	t.Cleanup(func() { reportTrouble = old })
	before := place
	t.Cleanup(func() { place = before })
	place = func(_ context.Context, _ *node.Node, need machine.Need) (machine.Choice, error) {
		return machine.Choice{Machine: need.Only, Why: "room"}, nil
	}
	for _, n := range []string{"one", "two", "three", "four"} {
		startHost(nw, n)
	}
	t.Setenv("LYNK_HOME", nw.Node["one"].Home)
	return nw
}
func TestSiteReturnedStackBacksUp(t *testing.T) {
	for _, hub := range []bool{true, false} {
		t.Run(fmt.Sprint("hub reachable:", hub), func(t *testing.T) {
			testHelper(t)
			nw := fourPeers(t)
			name, dir, a, b := diskStackName(), t.TempDir(), t.TempDir(), t.TempDir()
			write(t, filepath.Join(a, "library"), "first")
			write(t, filepath.Join(dir, "compose.yaml"), diskStack(name, a)+diskNetwork)
			cleanupStack(t, nw, name)
			nw.call(true, "publish", name, dir, "--on", "two", "--data", a+":/shared", "--to", "three", "--when", "0 3 * * *")
			nw.call(true, "backup", name)
			j := nw.hosts["two"].lock(name)
			stale, e := Get(j.Settings(), name)
			must(t, e)
			// Both machines share one Docker. Retire the old slot while keeping the
			// live settings that the returning machine saw before losing contact.
			must(t, j.stop(t.Context()))
			j.unlock()
			nw.Stop("two")
			write(t, filepath.Join(a, "library"), "old data of two")
			nw.call(true, "move", name, "four", "--gone", "--data", b+":/shared")
			write(t, filepath.Join(b, "library"), "the family's new data")
			nw.call(true, "backup", name)
			store := nw.Node["three"].Data("site-backups", name)
			n := len(backups(store))
			nw.call(true, "clean", name, "--on", "four")
			if !hub {
				nw.Stop("one")
			}
			startHost(nw, "two")
			j = nw.hosts["two"].lock(name)
			defer j.unlock()
			if _, e = j.confirmedBackup(t.Context(), stale); e != errBackupOwner || len(backups(store)) != n {
				t.Fatal("stale stack could replace the current backup", e)
			}
		})
	}
}
