package site

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

func TestRecoveryGoneDamagedRecord(t *testing.T) {
	t.Parallel()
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

func TestRecoveryJournalAfterRm(t *testing.T) {
	t.Parallel()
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
	nw.try("restore", "demo", "--undo")
	if _, ok := nw.try("publish", "demo", dir, "--on", "two"); !ok {
		t.Fatal("no command undoes it, and the name cannot be used on that machine")
	}
	if len(findCopies(nw.Node["two"].Data(), "photo")) == 0 {
		t.Fatal("LOST the data of the removed site")
	}
}

func TestRecoveryGoneBadDownload(t *testing.T) {
	t.Parallel()
	nw := setup(t, "three")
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

// The list of set-aside copies is unreadable.
func TestOutageBadIndex(t *testing.T) {
	t.Parallel()
	nw := setup(t)
	publishFixture(t, nw, "one")
	nw.call(true, "backup", "demo")
	write(t, nw.Node["two"].Data("site-copies", "demo.json"), "")
	for _, args := range [][]string{{"restore", "demo"}, {"restore", "demo", "--undo"}, {"clean", "demo"}, {"start", "demo"}, {"backup", "demo"}, {"stop", "demo"}} {
		nw.try(args...)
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

// It runs alone: a command that another test starts holds a copy of the released lock for a moment.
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

func moveFixture(t *testing.T) (nw *network, src, dst string) {
	testHelper(t)
	nw = setup(t, "three")
	src, dst = t.TempDir(), t.TempDir()
	direct(t, src, dst)
	j, _ := stackFixture(t, nw, src)
	write(t, filepath.Join(j.version(1), "version.json"), "{}")
	j.tell()
	j.unlock()
	empty(t, nw.hosts["three"], src, dst)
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

// 3. The hub gets older settings for a moment: admin recover from a copy of up to 15 minutes ago, or admin undo of the move.
func TestOutageOldHubSetsLiveSiteAside(t *testing.T) {
	t.Parallel()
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
	nw.try("start", "demo")
	nw.try("restore", "demo", "--undo")
	nw.try("publish", "demo", dir)
	inspect()
	if got := string(fileBytes(live)); got != "photo of today" {
		t.Fatalf("the site is %s with data %q. The live data is in %v and no command puts it back", nw.site().On, got, findCopies(nw.Node["one"].Data("moved-sites"), "photo"))
	}
}

// An unreadable journal in the middle of a swap. Nothing may start the site without its data. After a restore LYNK looks
// after it again.
func TestOutageStartsAfterBadJournal(t *testing.T) {
	t.Parallel()
	nw := setup(t)
	_, data := publishFixture(t, nw, "one")
	nw.call(true, "backup", "demo")
	nw.call(true, "set", "demo", "--when", "* * * * *")
	m := nw.hosts["two"]
	j := m.lock("demo")
	must(t, j.stop(t.Context()))
	stage := ".lynk-before-" + time.Now().UTC().Format(stamp)
	must(t, os.MkdirAll(j.path(stage), 0700))
	must(t, os.Rename(j.path("data"), j.path(stage, "old")))
	must(t, os.WriteFile(j.path(journal), nil, 0600))
	j.unlock()
	m.cleanPartials()
	nw.try("set", "demo", "--copies", "5")
	j = m.lock("demo")
	if j.live.Version != 0 {
		t.Fatal("a change of the number of copies started the site without its data")
	}
	j.inspect(t.Context(), nw.site())
	if j.st.State == "live" {
		t.Fatal("15 seconds later LYNK starts the site itself, without its data")
	}
	j.unlock()
	nw.call(true, "restore", "demo")
	before := len(backups(backupStore(nw, "one")))
	j = m.lock("demo")
	defer j.unlock()
	j.st.NextBackup = time.Now().Add(-time.Minute)
	j.st.LastBackup = time.Now().Add(-time.Hour)
	j.inspect(t.Context(), nw.site())
	if j.st.State != "live" || string(fileBytes(filepath.Join(data, "photo"))) != "photo" {
		t.Fatal("the restore did not bring the site back:", j.st.State, j.st.Text)
	}
	if len(backups(backupStore(nw, "one"))) != before+1 {
		t.Fatal("the site is live, and LYNK never again makes a scheduled backup")
	}
}

// Everything that can happen to a file between the two passes. What arrives must be what was there at the stop.
func TestOutageChangesBetweenPasses(t *testing.T) {
	slow(t)
	t.Parallel()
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
	must(t, os.Chmod(p("deep/a"), 0750))
	x := &job{manager: m, name: "owner", dir: t.TempDir()}
	groups, e := os.Getgroups()
	must(t, e)
	must(t, x.volume(t.Context(), src, true, nil, nil, `chgrp "$1" owner deep`, "x", fmt.Sprint(groups[len(groups)-1])))
	want := treeSnapshot(t, m, src)
	if out, ok := nw.try("move", "demo", "three", "--data", dst+":/d0"); !ok {
		t.Fatal(out)
	}
	if got := treeSnapshot(t, nw.hosts["three"], dst); got != want {
		t.Fatalf("differs.\n%s\n--- was\n%s", got, want)
	}
	// Back again only over the very files that were moved.
	j = m.lock("demo")
	returns := j.returning(t.Context(), src)
	must(t, os.WriteFile(p("inplace"), []byte("3 inplace"), 0600))
	must(t, os.Chtimes(p("inplace"), at, at))
	if !returns || j.returning(t.Context(), src) {
		t.Error("did not notice the changed file with its original time. Before the change:", returns)
	}
	j.unlock()
	nw.call(false, "move", "demo", "two", "--data", src+":/d0")
	if string(fileBytes(p("inplace"))) != "3 inplace" {
		t.Fatal("changed file overwritten")
	}
}

func TestSalvageUnreadableSource(t *testing.T) {
	t.Parallel()
	t.Run("unsupported ACL", func(t *testing.T) {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		must(t, tw.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, PAXRecords: map[string]string{"SCHILY.acl.access": "user::rwx,group::---,other::---"}}))
		must(t, tw.Flush())
		v := entry{Path: ".", Type: "d"}
		must(t, copyRecord(&b, io.Discard, &v))
		must(t, fits(false, v))
		if e := fits(true, v); e == nil || !strings.Contains(e.Error(), "ACL") {
			t.Fatal("did not refuse an unsupported ACL", e)
		}
		if fits(false, entry{UserAttrs: "{}"}) == nil {
			t.Fatal("did not refuse user attributes elsewhere")
		}
	})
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
	t.Parallel()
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

// The disk goes away and an empty one comes in its place. The app must not begin anew on it, and the good backups must stay.
func TestSiteEmptyDisk(t *testing.T) {
	slow(t)
	t.Parallel()
	testHelper(t)
	nw := setup(t)
	disk := t.TempDir()
	data := filepath.Join(disk, "data")
	direct(t, data)
	library := filepath.Join(data, "library")
	write(t, library, "the family's library")
	j, s := stackFixture(t, nw, data)
	write(t, filepath.Join(j.version(1), "version.json"), "{}")
	_, e := j.backup(t.Context(), s)
	must(t, e)
	must(t, node.WriteJSON(j.path("last-disks.json"), s.disks())) // where it ran last
	stopped := s
	s.Stopped = time.Time{}
	saveFixture(t, nw.hosts["two"], s)
	must(t, os.Rename(data, filepath.Join(disk, "dead")))
	j.inspect(t.Context(), s)
	if j.st.State != "waiting" {
		t.Fatal("did not wait for the disk:", j.st.State, j.st.Text)
	}
	must(t, os.Mkdir(data, 0755))
	for range 2 {
		j.inspect(t.Context(), s)
		if j.st.State != "waiting" || !strings.Contains(j.st.Text, "empty") {
			t.Fatal("the app may start by itself on the empty folder:", j.st.State, j.st.Text)
		}
	}
	j.unlock()
	nw.call(false, "backup", "demo")
	saveFixture(t, nw.hosts["two"], stopped) // there is no app here to start
	nw.call(true, "restore", "demo")
	if string(fileBytes(library)) != "the family's library" {
		t.Fatal("the restore did not bring the library back")
	}
	nw.call(true, "backup", "demo")
	store := backupStore(nw, "one")
	for _, id := range backups(store) {
		var snap snapshot
		must(t, readManifest(filepath.Join(store, id), &snap))
		if !slices.ContainsFunc(snap.Folders["host0"], func(v entry) bool { return v.Path == "library" }) {
			t.Fatal("a backup of the empty folder pushes out the good ones")
		}
	}
}

// The dead machine returns with other data, while the site runs elsewhere.
func TestSiteReturnedMachine(t *testing.T) {
	t.Parallel()
	nw := setup(t, "three")
	dir, data := publishFixture(t, nw, "three")
	nw.call(true, "set", "demo", "--when", "0 3 * * *")
	nw.call(true, "backup", "demo")
	stale := nw.site()
	write(t, filepath.Join(data, "photo"), "newer on two")
	nw.Stop("two")
	nw.call(true, "move", "demo", "one", "--gone")
	write(t, nw.Node["one"].Data("sites", "demo", "data", "photo"), "newest on one")
	nw.call(true, "backup", "demo")
	store := backupStore(nw, "three")
	n := len(backups(store))
	refused := func(when string) {
		t.Helper()
		j := nw.hosts["two"].lock("demo")
		defer j.unlock()
		j.st.Schedule = j.Settings().Network().Zone + " 0 3 * * *"
		j.st.NextBackup = time.Now().Add(-time.Minute) // three o'clock went by while it was off
		j.st.LastBackup = time.Now().Add(-24 * time.Hour)
		j.inspect(t.Context(), stale)
		if _, e := j.confirmedBackup(t.Context(), stale); e != errBackupOwner || len(backups(store)) != n {
			t.Fatal("the machine that was replaced has put its old data on top of the backups", when, e)
		}
	}
	nw.Stop("one")
	startHost(nw, "two")
	refused("while the hub is away")
	startHost(nw, "one")
	two := nw.hosts["two"]
	nw.Wait("settings", func() bool { s, e := Get(two.Settings(), "demo"); return e == nil && s.On == "one" })
	refused("with the hub back")
	for range 3 {
		two.stopMoved(t.Context())
	}
	if out := nw.call(true, "show", "demo"); !strings.Contains(out, data) {
		t.Fatal("show does not name the newer data on the machine that came back")
	}
	nw.call(true, "rm", "demo")
	nw.call(true, "publish", "demo", dir, "--on", "two")
	if exists(filepath.Join(data, "photo")) {
		t.Fatal("new site adopted old data")
	}
	kept := false
	for _, path := range findCopies(nw.Node["two"].Data(), "photo") {
		kept = kept || string(fileBytes(path)) == "newer on two"
	}
	if !kept {
		t.Fatal("LOST the newer data")
	}
}
