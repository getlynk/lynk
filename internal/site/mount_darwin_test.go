package site

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMacMount(t *testing.T) {
	dir := t.TempDir()
	if !isMount("/") || isMount(dir) || isMount(filepath.Join(dir, "missing")) {
		t.Fatal("cannot distinguish the root mount from an ordinary folder")
	}
}

func TestMacChangeTime(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "row")
	stamp := time.Unix(1700000000, 123456789)
	inventory := func(contents string) entry {
		t.Helper()
		must(t, os.WriteFile(path, []byte(contents), 0600))
		must(t, os.Chtimes(path, stamp, stamp))
		list, e := hostList(dir)
		must(t, e)
		return list[1]
	}
	before := inventory("old")
	time.Sleep(10 * time.Millisecond)
	after := inventory("new")
	if before.Time != after.Time || before.Changed == after.Changed {
		t.Fatal("same-size rewrite with preserved modification time went undetected")
	}
}
func TestMacFolderAccess(t *testing.T) {
	slow(t)
	testHelper(t)
	n := setup(t)
	j := n.hosts["two"].lock("demo")
	defer j.unlock()
	d := t.TempDir()
	defer os.Chmod(d, 0700)
	s := Site{Name: "demo", Kind: "stack", Data: []Folder{{Host: d, Inside: "/shared"}}}
	stamp := time.Unix(1700000000, 123456789)
	must(t, os.Chtimes(d, stamp, stamp))
	must(t, j.access(t.Context(), s))
	st, e := os.Stat(d)
	must(t, e)
	if !st.ModTime().Equal(stamp) {
		t.Error("access changed timestamp", st.ModTime())
	}
	must(t, os.Chmod(d, 0500))
	s.Data[0].Read = true
	must(t, j.access(t.Context(), s))
	s.Data[0].Read = false
	if e := j.access(t.Context(), s); e == nil || !strings.Contains(e.Error(), "Docker cannot access") {
		t.Error("expected write refusal", e)
	}
	must(t, os.Chmod(d, 0000))
	s.Data[0].Read = true
	if e := j.access(t.Context(), s); e == nil {
		t.Error("expected read refusal")
	}
}
