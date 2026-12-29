package site

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/settings"
	"golang.org/x/sys/unix"
)

func TestDesktopACLRestore(t *testing.T) {
	slow(t)
	testHelper(t)
	nw := setup(t)
	ctx := t.Context()
	dir := t.TempDir()
	j := nw.hosts["two"].lock("demo")
	desktop, e := j.desktop(ctx, dir)
	j.tell()
	j.unlock()
	must(t, e)
	if !desktop {
		t.Skip("needs Docker Desktop shared folders")
	}
	write(t, filepath.Join(dir, "row"), "original")
	before, e := os.Stat(dir)
	must(t, e)
	s := Site{Name: "demo", On: "two", Kind: "stack", Service: "web", Inner: 8080, Port: 8500, Version: 1, Stopped: time.Now(), Data: []Folder{{Host: dir, Inside: "/db"}}, Backup: &Backup{To: "one"}}
	_, e = nw.Node["two"].Save(ctx, "test", "ACL fixture", func(settings.Files) (map[string]string, error) {
		return map[string]string{"sites/demo.yaml": settings.Encode(s)}, nil
	})
	must(t, e)
	nw.Wait("site settings", func() bool { _, err := Get(nw.hosts["two"].Settings(), "demo"); return err == nil })
	var b bytes.Buffer
	must(t, json.NewEncoder(&b).Encode(snapshot{Docker: true, Targets: map[string]string{"host0": "/db"}, Folders: map[string][]entry{"host0": {{Path: ".", Type: "d", Owner: "0:0"}, {Path: "row", Type: "f", Owner: "0:0"}}}}))
	tw := tar.NewWriter(&b)
	must(t, tw.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0700}))
	must(t, tw.WriteHeader(&tar.Header{Name: "row", Typeflag: tar.TypeReg, Mode: 0600, PAXRecords: map[string]string{"SCHILY.acl.access": "user::rw-,group::---,other::---"}}))
	must(t, tw.Close())
	res, e := nw.Node["two"].Peer(ctx, "one", "PUT", "/site/copy/demo", nil, &b)
	must(t, e)
	res.Body.Close()
	msg := nw.call(false, "restore", "demo")
	if !strings.Contains(msg, "Docker Desktop cannot restore Linux ACLs") {
		t.Errorf("missing ACL explanation: %s", msg)
	}
	checkOriginal(t, dir, "original", before.ModTime())
}

func checkOriginal(t *testing.T, dir, want string, stamp time.Time) {
	t.Helper()
	files, e := os.ReadDir(dir)
	must(t, e)
	if (len(files) != 1 && (len(files) != 2 || !strings.HasPrefix(files[0].Name(), ".lynk-before-"))) || string(fileBytes(filepath.Join(dir, "row"))) != want {
		t.Fatal("changed files or leftover staging directory")
	}
	info, e := os.Stat(dir)
	must(t, e)
	if !info.ModTime().Equal(stamp) {
		t.Error("directory time changed")
	}
}

func TestDesktopUndo(t *testing.T) {
	slow(t)
	testHelper(t)
	nw := setup(t)
	m := nw.hosts["two"]
	j := m.lock("demo")
	defer j.unlock()
	ctx := t.Context()
	s := Site{Name: "demo", Kind: "stack", On: "two", Stopped: time.Now(), Backup: &Backup{To: "one"}, Data: []Folder{{Host: t.TempDir(), Inside: "/a"}, {Host: t.TempDir(), Inside: "/b"}}}
	desktop, e := j.desktop(ctx, s.Data[0].Host)
	must(t, e)
	if !desktop {
		t.Skip("needs Docker Desktop shared folders")
	}
	for _, v := range s.Data {
		write(t, filepath.Join(v.Host, "row"), "backup")
		must(t, unix.Setxattr(v.Host, "user.test", []byte("backup"), 0))
		must(t, unix.Setxattr(v.Host, "user.onlybackup", []byte("new"), 0))
	}
	_, e = j.backup(ctx, s)
	must(t, e)
	stamp := time.Unix(1700000000, 123456789)
	for _, v := range s.Data {
		write(t, filepath.Join(v.Host, "row"), "current")
		must(t, unix.Setxattr(v.Host, "user.test", []byte("current"), 0))
		must(t, unix.Removexattr(v.Host, "user.onlybackup"))
		must(t, os.Chtimes(v.Host, stamp, stamp))
	}
	swaps := 0
	m.afterSwap = func(i int) error {
		swaps++
		if i == 1 {
			return os.ErrInvalid
		}
		return nil
	}
	if e = j.restore(ctx, s, request{}); e == nil || swaps != 2 {
		t.Fatalf("expected second swap to fail, got %d swaps: %v", swaps, e)
	}
	for _, v := range s.Data {
		checkOriginal(t, v.Host, "current", stamp)
		b := make([]byte, 32)
		if _, err := unix.Getxattr(v.Host, "user.onlybackup", b); err != unix.ENOATTR {
			t.Error("backup attribute survived undo")
		}
		n, e := unix.Getxattr(v.Host, "user.test", b)
		must(t, e)
		if string(b[:n]) != "current" {
			t.Error("root attribute changed")
		}
	}
}

func TestDesktopSkipSpecialAttrs(t *testing.T) {
	// Inventory reports special files as skipped. They must not be opened.
	dir := t.TempDir()
	must(t, hostAttrs(dir, []entry{{Path: "app.sock", Type: "s"}, {Path: "pipe", Type: "p"}}))
	if hostAttrs(dir, []entry{{Path: "missing", Type: "f"}}) == nil {
		t.Fatal("ignored a missing regular file")
	}
}

func TestDesktopInterruptedStaging(t *testing.T) {
	nw := setup(t)
	j := nw.hosts["two"].lock("demo")
	defer j.unlock()
	dir := t.TempDir()
	stage := ".lynk-before-" + time.Now().UTC().Format(stamp)
	old := []entry{{Path: ".", Type: "d", Time: "1700000000.123456789"}}
	must(t, j.mark(restoreRecord{Stage: stage, Folders: []string{dir}, Original: map[string][]entry{dir: old}}, "staged"))
	must(t, os.Mkdir(filepath.Join(dir, stage), 0700))
	must(t, unix.Setxattr(dir, "user.live", []byte("live"), 0))
	must(t, j.undoRestore(t.Context(), Site{Name: "demo", Kind: "stack"}))
	info, e := os.Stat(dir)
	must(t, e)
	if !info.ModTime().Equal(time.Unix(1700000000, 123456789)) {
		t.Fatal("stage changed the root modification time")
	}
	if _, e := unix.Getxattr(dir, "user.live", nil); e != nil {
		t.Fatal("lost live attribute", e)
	}
}

func TestDesktopSkipUnreadable(t *testing.T) {
	slow(t)
	n, src, dst := moveFixture(t)
	j := n.hosts["two"].lock("demo")
	desktop, e := j.desktop(t.Context(), src)
	j.unlock()
	must(t, e)
	if !desktop {
		t.Skip("needs Docker Desktop shared folders")
	}

	good := "nested/- odd\nfile"
	write(t, filepath.Join(src, good), "kept")
	locked := filepath.Join(src, "locked")
	must(t, os.Mkdir(locked, 0000))
	defer os.Chmod(locked, 0700)
	if _, err := os.ReadDir(locked); err == nil {
		t.Skip("can read mode 000")
	}
	n.call(false, "backup", "demo", "--skip-damaged")
	must(t, os.Chmod(locked, 0700))
	bad := filepath.Join(src, "broken")
	write(t, bad, "unreadable")
	must(t, os.Chmod(bad, 0000))
	defer os.Chmod(bad, 0600)
	n.call(false, "backup", "demo")
	if out := n.call(true, "backup", "demo", "--skip-damaged"); !strings.Contains(out, bad) {
		t.Fatal("backup did not name the omitted file")
	}
	store := backupStore(n, "one")
	ids := backups(store)
	if len(ids) != 1 {
		t.Fatal("expected one successful backup")
	}
	var snap snapshot
	must(t, readManifest(filepath.Join(store, ids[0]), &snap))
	found := false
	for _, v := range snap.Folders["host0"] {
		if v.Path == "broken" {
			t.Fatal("included unreadable file")
		}
		if v.Path == good {
			found = true
		}
	}
	if !found {
		t.Fatal("lost readable file")
	}
	args := []string{"move", "demo", "three", "--data", dst + ":/d0"}
	n.call(false, args...)
	if out := n.call(true, append(args, "--skip-damaged")...); strings.Count(out, bad) != 1 {
		t.Fatal("move must name the omitted file once")
	}
	if exists(filepath.Join(dst, "broken")) || string(fileBytes(filepath.Join(dst, good))) != "kept" {
		t.Fatal("wrong files after move")
	}
}

func TestDesktopReadOnlyFolders(t *testing.T) {
	slow(t)
	n, src, dst := moveFixture(t)
	ctx := t.Context()
	j := n.hosts["two"].lock("demo")
	desktop, e := j.desktop(ctx, src)
	must(t, e)
	if !desktop {
		j.unlock()
		t.Skip("needs Docker Desktop shared folders")
	}
	s := n.site()
	name := "read only\nfolder"
	p := func(path string) string { return filepath.Join(src, name, path) }
	for _, file := range []string{"a", "b", "sub/c", "sub/d"} {
		write(t, p(file), file)
	}
	must(t, os.Link(p("a"), p("sub/link")))
	must(t, os.Chmod(p("a"), 0440))
	must(t, os.Chmod(p("sub/c"), 0444))
	for _, d := range []string{"sub", "."} {
		must(t, os.Chmod(p(d), 0500))
	}
	want := treeSnapshot(t, j.manager, src)
	_, e = j.backup(ctx, s)
	must(t, e)
	ids := backups(backupStore(n, "one"))
	q := request{From: "one", Copy: ids[0], Action: "recover", Skip: true}
	must(t, os.WriteFile(p("b"), []byte("changed"), 0600))
	changed := treeSnapshot(t, j.manager, src)
	body, clean, e := j.fetchRecords(ctx, s, q, "one", "/site/copy/demo?copy="+q.Copy+"&skip=1")
	must(t, e)
	defer body.Close()
	must(t, j.receiveData(ctx, s, body, t.TempDir(), false))
	clean()
	check := func(m *manager, dir, expected string) {
		t.Helper()
		for path, mode := range map[string]os.FileMode{".": 0500, "sub": 0500, "a": 0440, "sub/c": 0444} {
			st, err := os.Stat(filepath.Join(dir, name, path))
			must(t, err)
			if st.Mode().Perm() != mode {
				t.Fatalf("Mac mode %s = %o, want %o", path, st.Mode().Perm(), mode)
			}
		}
		if got := treeSnapshot(t, m, dir); got != expected {
			t.Fatalf("got %s\nwant %s", got, expected)
		}
	}
	check(j.manager, src, want)
	must(t, j.undoRestore(ctx, s))
	check(j.manager, src, changed)
	must(t, j.cleanSaved(ctx))
	if left, _ := filepath.Glob(filepath.Join(src, ".lynk-before-*")); len(left) > 0 {
		t.Fatal("saved copy left after cleaning")
	}
	// Interrupt a move after the nested files have begun to arrive.
	stream, e := j.stream(ctx, s, snapshot{}, true)
	must(t, e)
	data, e := io.ReadAll(stream)
	stream.Close()
	must(t, e)
	target := s
	target.On, target.Data = "three", []Folder{{Host: dst, Inside: "/d0"}}
	d := n.hosts["three"].lock("demo")
	d.receiving, d.priming = true, true
	cut := bytes.LastIndex(data, []byte(name+"/sub/d"))
	if cut < 0 {
		t.Fatal("missing nested file record")
	}
	if e = d.receive(ctx, bytes.NewReader(data[:cut]), target); e == nil || !strings.Contains(e.Error(), "damaged record") {
		t.Fatal("expected a truncated record", e)
	}
	d.unlock()
	j.unlock()
	if out := n.call(true, "move", "demo", "three", "--data", dst+":/d0", "--skip-damaged"); !strings.Contains(out, "Resumed") {
		t.Fatal("did not resume", out)
	}
	check(n.hosts["three"], dst, treeSnapshot(t, n.hosts["two"], src))
}
