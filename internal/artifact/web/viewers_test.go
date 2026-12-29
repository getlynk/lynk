package web

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/artifact/store"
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
func TestArchiveTotal(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "files")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z := zip.NewWriter(f)
	for i := range mostEntries + 1 {
		_, err := z.CreateRaw(&zip.FileHeader{Name: fmt.Sprint(i), UncompressedSize64: 1 << 63})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	_, more, total, err := listed(t.Context(), "files.zip", f)
	if err != nil || more != 1 || total != (mostEntries+1)*float64(1<<63) {
		t.Fatal(more, total, err)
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
func TestMarkdownDiagramFrame(t *testing.T) {
	var out bytes.Buffer
	if err := pages.ExecuteTemplate(&out, "media", map[string]any{"S": stage{How: "markdown"}, "Item": store.Item{}, "InChat": true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "allow-scripts") || !strings.Contains(inLight(httptest.NewRequest("GET", "/?light=1", nil), markdownStart), "data-light") {
		t.Fatal(out.String())
	}
}
func TestViewerAssets(t *testing.T) {
	for _, name := range []string{"README.md", "mermaid.js"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Accept-Encoding", "gzip")
		New(nil).asset(w, r, name)
		if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/") || name == "mermaid.js" && w.Header().Get("Vary") != "Accept-Encoding" {
			t.Fatal(w.Header())
		}
	}
}
func TestNativePDF(t *testing.T) {
	st := stage{How: "pdf", Src: "report.pdf"}
	New(nil).visible(&st, "", store.File{Path: st.Src})
	if st.How != "pdf" || st.Src == "" {
		t.Fatal(st)
	}
}
func TestTableRecordLimit(t *testing.T) {
	n, all, err := readTable("a.csv", strings.NewReader("a,b\n\""+strings.Repeat("x\n", 1<<20)+"\""), 10, 100, func([]string) error { return nil })
	if err != nil || n != 1 || all {
		t.Fatal(n, all, err)
	}
}
func TestTableNumbers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("needs node")
	}
	js := string(own()["table.js"])
	start, end := strings.Index(js, "const numeric"), strings.Index(js, "// One sheet")
	if start < 0 || end < start {
		t.Fatal("missing number functions")
	}
	if err := exec.Command(node, "-e", js[start:end]+`if(numeric("01.12.2026")||!numeric("(500)")||amount("(500)")!==-500||amount("($123.45)")!==-123.45)process.exit(1)`).Run(); err != nil {
		t.Fatal(err)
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
