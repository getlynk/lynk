package web

import (
	"bytes"
	"os"
	"testing"
)

func TestSampleReaders(t *testing.T) {
	t.Parallel()
	for name, render := range map[string]func([]byte) ([]byte, error){"heights.ipynb": notebookPage, "lane.epub": func(b []byte) ([]byte, error) { return bookPage(t.Context(), b) }} {
		b, e := os.ReadFile("../testdata/samples/" + name)
		if e != nil {
			t.Fatal(e)
		}
		page, e := render(b)
		if e != nil || len(page) == 0 || bytes.Contains(page, []byte("<script>A SCRIPT RAN</script>")) {
			t.Fatal(name, e)
		}
	}
	f, e := os.Open("../testdata/samples/bundle.zip")
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	if b, e := archivePage(t.Context(), "bundle.zip", f); e != nil || len(b) == 0 {
		t.Fatal(e)
	}
}
