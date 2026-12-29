package made

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestUntrustedResult(t *testing.T) {
	for _, bad := range []tar.Header{
		{Name: "../outside", Typeflag: tar.TypeReg}, {Name: "link.webp", Typeflag: tar.TypeSymlink, Linkname: "target"},
		{Name: "picture.webp", Typeflag: tar.TypeReg, Size: mostBytes + 1}, {Name: "made.json", Typeflag: tar.TypeReg},
	} {
		var b bytes.Buffer
		w := tar.NewWriter(&b)
		facts := []byte(`{"kind":"sheet"}`)
		if e := w.WriteHeader(&tar.Header{Name: "made.json", Size: int64(len(facts))}); e != nil {
			t.Fatal(e)
		}
		w.Write(facts)
		if e := w.WriteHeader(&bad); e != nil {
			t.Fatal(e)
		}
		if _, e := unpack(&b, t.TempDir()); e == nil {
			t.Fatal(bad.Name)
		}
	}
}

func TestPreviewLimits(t *testing.T) {
	root := t.TempDir()
	old := filepath.Join(root, fmt.Sprint(Version), "preview-old")
	if err := os.MkdirAll(old, 0700); err != nil {
		t.Fatal(err)
	}
	m := New(t.Context(), root, func(context.Context, string) *exec.Cmd { return nil }, func() bool { return true })
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	write := func(io.Writer) error { t.Fatal("started preview"); return nil }
	if err := m.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.PreviewContext(ctx, write); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	<-m.slot
	m.Full = func() bool { return true }
	if _, err := m.PreviewContext(t.Context(), write); !errors.Is(err, ErrNotNow) {
		t.Fatal(err)
	}
}
func TestMissingConverterIsTemporary(t *testing.T) {
	root := t.TempDir()
	m := New(t.Context(), root, func(ctx context.Context, _ string) *exec.Cmd {
		return exec.CommandContext(ctx, filepath.Join(root, "missing"))
	}, func() bool { return true })
	m.Open = func(string, string) (*os.File, error) { return os.Open(os.DevNull) }
	of := Of{"test", "sha256:" + strings.Repeat("a", 64), "pdf"}
	if _, err := m.Wait(t.Context(), of); !errors.Is(err, ErrNotNow) {
		t.Fatal(err)
	}
	if _, ok := m.Facts(of); ok {
		t.Fatal("cached a temporary failure")
	}
}
