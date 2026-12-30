package site

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMacFiles(t *testing.T) {
	dir := t.TempDir()
	if !isMount("/") || isMount(dir) || isMount(filepath.Join(dir, "missing")) {
		t.Fatal("cannot distinguish the root mount from an ordinary folder")
	}
	// Inventory reports special files as skipped. They must not be opened.
	must(t, hostAttrs(dir, []entry{{Path: "app.sock", Type: "s"}, {Path: "pipe", Type: "p"}}))
	if hostAttrs(dir, []entry{{Path: "missing", Type: "f"}}) == nil {
		t.Fatal("ignored a missing regular file")
	}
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
