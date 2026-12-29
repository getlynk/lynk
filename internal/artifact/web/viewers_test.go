package web

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
)

func sampleBook(t *testing.T, chapter string, repeats int) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, data := range map[string]string{
		"./META-INF/container.xml": `<container><rootfiles><rootfile full-path="book.opf"/></rootfiles></container>`,
		"book.opf":                 `<package><manifest><item id="one" href="one.html?q#here"/></manifest><spine>` + strings.Repeat(`<itemref idref="one"/>`, repeats) + `</spine></package>`,
		"./one.html":               chapter,
	} {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(w, data)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func TestBookBudget(t *testing.T) {
	b := sampleBook(t, "<!--"+strings.Repeat("x", 1<<20)+"-->", 50)
	p, err := bookPage(t.Context(), b)
	if n := bytes.Count(p, []byte("<article>")); err != nil || n == 0 || n > 36 {
		t.Fatal(n, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := bookPage(ctx, b); err != context.Canceled {
		t.Fatal(err)
	}
}
func TestBookEncodingAndDirection(t *testing.T) {
	p, err := bookPage(t.Context(), sampleBook(t, "<p dir=rtl>caf\xe9</p><p dir=bad>x</p>", 1))
	if err != nil || !strings.Contains(string(p), `<p dir="rtl">café</p>`) || strings.Contains(string(p), "bad") {
		t.Fatal(string(p), err)
	}
}
func TestMarkdownEncoding(t *testing.T) {
	for _, text := range []string{"\xef\xbb\xbf# Hi", "# Hi\n\ncaf\xe9", "\xff\xfe#\x00 \x00H\x00i\x00"} {
		p, err := rendered([]byte(text))
		if err != nil || !strings.Contains(string(p), "<h1>Hi</h1>") {
			t.Fatal(string(p), err)
		}
	}
	p, err := rendered([]byte("Hello[^1]\n\n[^1]: note"))
	if err != nil || !strings.Contains(string(p), "footnote-ref") {
		t.Fatal(string(p), err)
	}
}
func TestTableRecordLimit(t *testing.T) {
	n, all, err := readTable("a.csv", strings.NewReader("a,b\n\""+strings.Repeat("x\n", 1<<20)+"\""), 10, 100, func([]string) error { return nil })
	if err != nil || n != 1 || all {
		t.Fatal(n, all, err)
	}
}

func TestCancelledArchive(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "sample")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z := gzip.NewWriter(f)
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := archivePage(ctx, "a.tar.gz", f); err != context.Canceled {
		t.Fatal(err)
	}
}
