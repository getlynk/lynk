package web

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/artifact/store"
)

func TestOriginsAndSignedFiles(t *testing.T) {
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
	h := New(s)
	h.ContentURL = "https://hub.example:8444"
	const name = "index.html"
	var files []store.File
	for p, text := range map[string]string{name: "<script>1</script>", "note.md": "<script>1</script> [go](javascript:alert(1))"} {
		sum := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(text)))
		if e := s.Put(ctx, who.Space, sum, strings.NewReader(text)); e != nil {
			t.Fatal(e)
		}
		files = append(files, store.File{Path: p, Digest: sum})
	}
	item, _, e := s.Publish(ctx, who, "", store.Draft{Title: "sample", Files: files, Entry: name})
	if e != nil {
		t.Fatal(e)
	}
	path := strings.TrimPrefix(h.contentPath(who.Space, item.ID, 1), h.ContentURL)
	api, content := h.Handler(), h.Content()
	get := func(handler http.Handler, path string, code int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != code {
			t.Fatalf("%s got %d", path, rec.Code)
		}
		return rec
	}
	get(api, path+name, 404)
	for _, as := range []string{"preview", "part"} {
		if got := get(content, path+name+"?as="+as, 404).Header().Get("Cache-Control"); got != "no-store" {
			t.Fatal(as, got)
		}
	}
	get(content, "/api/artifacts", 404)
	page := get(api, "/o/"+item.ID, 200)
	if !strings.Contains(page.Body.String(), h.ContentURL+path) || !strings.Contains(page.Body.String(), `sandbox="allow-scripts`) {
		t.Fatal("frame is not isolated")
	}
	file := get(content, path+name, 200)
	policy := file.Header().Get("Content-Security-Policy")
	if !strings.HasPrefix(policy, "sandbox ") || strings.Contains(policy+page.Body.String(), "allow-same-origin") || !strings.Contains(policy, h.ContentURL+path) || file.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("missing content policy")
	}
	md := get(content, path+"note.md?as=markdown", 200).Body.String()
	if strings.Contains(md, "<script>1") || strings.Contains(md, "javascript:") {
		t.Fatal("unsafe Markdown")
	}
	get(content, strings.Replace(path, ".1.", ".2.", 1)+name, 404)
	expired := who.Space + "." + item.ID + ".1.1"
	get(content, "/c/"+expired+"."+h.sign(expired)+"/"+name, 410)
	download := "/api/artifacts/" + item.ID + "/versions/1/files/" + name
	if get(api, download, 200).Header().Get("Content-Disposition") != "attachment" {
		t.Fatal("active content on control origin")
	}
	req := httptest.NewRequest("GET", download, nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatal("cross-site read")
	}
	if e := s.Trash(ctx, who, item.ID); e != nil {
		t.Fatal(e)
	}
	get(content, path+name, 404)
	h.MaxObject = 2
	rec = httptest.NewRecorder()
	api.ServeHTTP(rec, httptest.NewRequest("PUT", "/api/objects/"+files[0].Digest, strings.NewReader("past the limit")))
	if rec.Code != 413 {
		t.Fatal(rec.Code)
	}
}

// Keep SQLite syncs off the disk when a memory-backed directory is available.
func storeDir(t *testing.T) string {
	t.Helper()
	if os.TempDir() == "/tmp" {
		if dir, err := os.MkdirTemp("/dev/shm", "lynk-store-"); err == nil {
			t.Cleanup(func() {
				if err := os.RemoveAll(dir); err != nil {
					t.Error(err)
				}
			})
			return dir
		}
	}
	return t.TempDir()
}
