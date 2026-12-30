package site

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
