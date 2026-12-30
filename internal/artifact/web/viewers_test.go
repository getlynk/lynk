package web

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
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
	t.Parallel()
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
func TestTableRecordLimit(t *testing.T) {
	t.Parallel()
	n, all, err := readTable("a.csv", strings.NewReader("a,b\n\""+strings.Repeat("x\n", 1<<20)+"\""), 10, 100, func([]string) error { return nil })
	if err != nil || n != 1 || all {
		t.Fatal(n, all, err)
	}
}
