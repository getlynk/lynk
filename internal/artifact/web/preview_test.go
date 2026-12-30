package web

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/artifact/made"
	"github.com/getlynk/lynk/internal/artifact/store"
)

// Every text gets a picture for its card: what reaches the package is one page that shows it, and what that needs.
func TestTextPreviews(t *testing.T) {
	t.Parallel()
	s, err := store.Open(storeDir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.MinFree = 0
	ctx := t.Context()
	who, err := s.Writer(ctx, "tailnet", false)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var answer bytes.Buffer
	z := tar.NewWriter(&answer)
	for name, text := range map[string]string{"made.json": `{"kind":"picture"}`, "picture.webp": "small", "desktop.webp": "wide", "mobile.webp": "phone"} {
		z.WriteHeader(&tar.Header{Name: name, Size: int64(len(text)), Mode: 0600})
		io.WriteString(z, text)
	}
	z.Close()
	if err := os.WriteFile(filepath.Join(dir, "answer"), answer.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	h := New(s)
	h.Made = made.New(ctx, t.TempDir(), func(ctx context.Context, _ string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", `cat >"$0/asked"; cat "$0/answer"`, dir)
	}, func() bool { return true })
	for name, want := range map[string][2]string{
		"docs/plan.md": {"# The plan\n\nSome **words**, <script>1</script> and a list\n\n- one\n- two\n\n| a | b |\n|---|---|\n| 1 | 2 |\n", "<strong>words</strong>"},
		"notes.txt":    {"plain </pre><script>1</script> words", "plain &lt;/pre&gt;&lt;script&gt;"},
		"sales.csv":    {"month,sum\nMay,12\n", "May,12"},
		"main.go":      {"package main\n\nfunc main() { println(\"hi\") }\n", "package"},
		"facts.json":   {`{"orchard": [1, 2, 3]}`, "orchard"},
	} {
		sum := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(want[0])))
		if err := s.Put(ctx, who.Space, sum, strings.NewReader(want[0])); err != nil {
			t.Fatal(err)
		}
		item, _, err := s.Publish(ctx, who, "", store.Draft{Title: name, Files: []store.File{{Path: name, Digest: sum}}, Entry: name})
		if err != nil {
			t.Fatal(err)
		}
		v, _ := item.Get(1)
		st, err := h.stage(item, v, "")
		if err != nil || !strings.HasSuffix(st.Thumb, "?as=preview") {
			t.Fatal(name, st.Thumb, err)
		}
		rec := httptest.NewRecorder()
		h.Content().ServeHTTP(rec, httptest.NewRequest("GET", st.Thumb[strings.Index(st.Thumb, "/c/"):], nil))
		if rec.Code != 200 || rec.Body.String() != "small" {
			t.Fatal(name, rec.Code, rec.Body)
		}
		asked, err := os.ReadFile(filepath.Join(dir, "asked"))
		if err != nil {
			t.Fatal(err)
		}
		if to := os.Getenv("LYNK_KEEP_PREVIEWS"); to != "" { // to look at them
			os.WriteFile(filepath.Join(to, filepath.Base(name)+".tar"), asked, 0600)
		}
		in := tar.NewReader(bytes.NewReader(asked))
		first, err := in.Next()
		page, _ := io.ReadAll(in)
		if err != nil || first.Name != filepath.Join(filepath.Dir(name), ".lynk-preview.html") || !strings.Contains(string(page), want[1]) || strings.Contains(string(page), "<script>1") || strings.Contains(string(page), "color-scheme:dark)") {
			t.Fatalf("%s: %v %s", name, err, page)
		}
	}
}
