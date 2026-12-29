package artifact

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/artifact/web"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/testnet"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func artifactCLI(t *testing.T) func(bool, string, ...string) fields {
	return func(ok bool, in string, argv ...string) fields {
		t.Helper()
		var out, log bytes.Buffer
		code := cli.Commands(Commands()).Main(t.Context(), append([]string{"artifact", "--json"}, argv...), strings.NewReader(in), &out, &log)
		var data fields
		if json.Unmarshal(out.Bytes(), &data) != nil || ok != (code == 0) {
			t.Fatalf("%v: %d %s", argv, code, out.String())
		}
		return data
	}
}

func TestPublish(t *testing.T) {
	net := testnet.New(t, "desk", "travel")
	var srv *Service
	net.Start("desk", func(d *node.Daemon) { srv = start(d, 0) })
	t.Setenv("LYNK_HOME", net.Node["travel"].Home)
	run := artifactCLI(t)
	run(false, "-----BEGIN PRIVATE KEY-----", "publish", "-", "--as", "x.md")
	private := net.Node["travel"].Home + "/.docker"
	if err := os.MkdirAll(private, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(private, "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	run(false, "", "publish", private)
	run(false, "", "publish", filepath.Join(private, "config.json"))
	dir := t.TempDir()
	for name, text := range map[string]string{"index.html": "<title>Garden</title><img src='a.png'>", "a.png": "test", ".env": "omit"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	data := run(true, "", "publish", filepath.Join(dir, "index.html"), "--from", filepath.Join(dir, "a.png"), "--recipe", "write it")
	if data["files"] != float64(2) || data["title"] != "Garden" {
		t.Fatal(data)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.png"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := sources(client{t.Context(), net.Node["travel"]}); err != nil {
		t.Fatal(err)
	}
	id := data["id"].(string)
	if run(true, "", "show", id)["source_changed"] != true {
		t.Fatal("file change not detected")
	}
	if err := os.Symlink(filepath.Join(dir, ".env"), filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	if got := run(true, "", "publish", dir)["files"]; got != float64(2) {
		t.Fatal("hidden files escaped", got)
	}
	link := data["link"].(string)
	run(true, "# Trees", "publish", "-", "--as", "x.md", "--to", link+"/v/1")
	if got := run(false, "# Late", "publish", "-", "--as", "x.md", "--to", link+"/v/1"); got["latest"] != float64(2) {
		t.Fatal(got)
	}
	if !strings.Contains(run(true, "", "read", id)["content"].(string), "Trees") {
		t.Fatal("missing words")
	}
	run(true, "", "diff", id)
	run(true, "", "show", link)
	run(true, "", "list")
	run(true, "", "rollback", id, "1")
	to := filepath.Join(t.TempDir(), "download")
	run(true, "", "get", id, "-o", to)
	run(false, "", "get", id, "-o", to)
	if b, _ := os.ReadFile(filepath.Join(to, "a.png")); string(b) != "test" {
		t.Fatal("wrong file")
	}
	run(true, "", "keep", id)
	run(true, "", "rename", id, "Grove")
	req := httptest.NewRequest("GET", "/api/artifacts/"+id+"/view", nil)
	rec := httptest.NewRecorder()
	srv.API.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), ":8444/c/") {
		t.Fatal(rec.Code, rec.Body.String())
	}
	for _, path := range []string{"/api/artifacts", "/c/invalid/a.html", "/a/" + id} {
		rec = httptest.NewRecorder()
		srv.Content.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 404 {
			t.Fatal(path, rec.Code)
		}
	}
	rec = httptest.NewRecorder()
	srv.API.ServeHTTP(rec, httptest.NewRequest("DELETE", "/api/artifacts/"+id, nil))
	if rec.Code != 403 {
		t.Fatal("cross-origin write")
	}
	req = httptest.NewRequest("POST", "/api/artifacts/"+id+"/asks", strings.NewReader(`{"text":"Please shorten it","version":1}`))
	req.Header.Set("Tailscale-User-Login", "reader@example.invalid")
	req.Header.Set("Origin", "https://desk.example.ts.net:8445")
	req.Header.Set("X-Lynk", "1")
	rec = httptest.NewRecorder()
	srv.API.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body.String())
	}
	ask := run(true, "", "asks", id)["asks"].([]any)[0].(map[string]any)
	if ask["by"] != "reader@example.invalid" {
		t.Fatal("wrong author")
	}
	run(true, "", "answer", ask["id"].(string), "Done", "--done")
	run(true, "", "rm", id)
	run(true, "", "restore", id)
	var out bytes.Buffer
	cli.Commands(Commands()).Main(t.Context(), []string{"admin", "mcp"}, strings.NewReader(`{"id":1,"method":"tools/call","params":{"name":"show","arguments":{"link":"`+id+`/v/1"}}}`), &out, &out)
	if !strings.Contains(out.String(), `"structuredContent"`) {
		t.Fatal(out.String())
	}
}

func TestPublishWhileMakingRoom(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for a publish retry")
	}
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.MinFree, s.MaxTotal = 0, 6
	net := testnet.New(t, "desk")
	net.Start("desk", func(d *node.Daemon) {
		d.Mux.Handle("/artifact/", http.StripPrefix("/artifact", web.New(s).Handler()))
	})
	t.Setenv("LYNK_HOME", net.Node["desk"].Home)
	run := artifactCLI(t)
	dir := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "one")
	write("b.txt", "two")
	old := run(true, "", "publish", dir)
	run(true, "", "rm", old["id"].(string))
	write("b.txt", "new") // uploading this removes the only copy of a.txt in the store
	if got := run(true, "", "publish", dir)["files"]; got != float64(2) {
		t.Fatal(got)
	}
}

func TestDeliveryAfterHubMove(t *testing.T) {
	ctx := t.Context()
	w := testnet.New(t, "hub", "maker", "next")
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.MinFree = 0
	writer := func(name string) store.Who {
		who, err := s.Writer(ctx, name, true)
		if err != nil {
			t.Fatal(err)
		}
		return who
	}
	maker := writer("maker")
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("hello")))
	if err := s.Put(ctx, maker.Space, digest, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	item, _, err := s.Publish(ctx, maker, "", store.Draft{Title: "Book", Files: []store.File{{Path: "x.txt", Digest: digest}}, MadeWith: json.RawMessage(`{"machine":"maker"}`)})
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.Ask(ctx, writer("hub"), item.ID, 1, "Make it shorter")
	if err != nil {
		t.Fatal(err)
	}
	try := func(name string) {
		if err := deliver(ctx, node.NewDaemon(w.Node[name]), s, writer(name)); err != nil {
			t.Fatal(err)
		}
	}
	try("hub")
	if s.SetAsk(ctx, writer("next"), id, "taken", "other", "") == nil {
		t.Fatal("second machine claimed work")
	}
	var calls atomic.Int32
	w.Start("maker", func(d *node.Daemon) {
		d.Mux.HandleFunc("POST /deliver", func(rw http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			node.Reply(rw, "thread")
		})
	})
	try("next")
	try("next")
	a, err := s.Asks(ctx, maker, "waiting", "")
	if err != nil || len(a) != 1 || a[0].Place != "thread" || a[0].TakenBy != "maker" || calls.Load() != 1 {
		t.Fatal(a, err, calls.Load())
	}
}

func TestReadsDuringMove(t *testing.T) {
	n := testnet.New(t, "desk")
	var srv *Service
	d := n.Start("desk", func(d *node.Daemon) { srv = start(d, 0) })
	if err := d.PauseWrites(t.Context()); err != nil {
		t.Fatal(err)
	}
	for url, want := range map[string]int{"/api/artifacts": 200, "/api/artifacts?look=1": 503} {
		w := httptest.NewRecorder()
		srv.API.ServeHTTP(w, httptest.NewRequest("GET", url, nil))
		if w.Code != want {
			t.Fatal(url, w.Code, w.Body.String())
		}
	}
}
