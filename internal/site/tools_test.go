package site

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

func TestLookups(t *testing.T) {
	if testing.Short() {
		t.Skip("publishes and changes a live app across two machines")
	}
	n := setup(t)
	var key, description atomic.Value
	key.Store("")
	description.Store("Find a book")
	var calls atomic.Int32
	var slow atomic.Bool
	started, release := make(chan struct{}, 8), make(chan struct{})
	var logs bytes.Buffer
	n.hosts["two"].Log = slog.New(slog.NewTextHandler(&logs, nil))
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/ready" {
			return
		}
		auth := ""
		if k := key.Load().(string); k != "" {
			auth = "Bearer " + k
		}
		if r.Header.Get("Authorization") != auth {
			t.Error("missing or incorrect app key")
			w.WriteHeader(401)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /.lynk/tools":
			fmt.Fprintf(w, `[{"name":"find","about":%q,"input":{"type":"object","required":["id"],"properties":{"id":{"type":"integer","minimum":1}}}},{"name":"all","about":"List books","input":{"type":"object"}}]`, description.Load())
		case "POST /.lynk/tools/find":
			calls.Add(1)
			data, _ := io.ReadAll(r.Body)
			if string(data) != `{"id":987654}` || r.Header.Get("Content-Type") != "application/json" {
				t.Error("wrong input")
			}
			if slow.Load() {
				started <- struct{}{}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			io.WriteString(w, "example book")
		case "POST /.lynk/tools/all":
			io.WriteString(w, strings.Repeat("a", 101<<10))
		default:
			t.Error("wrong route")
			w.WriteHeader(404)
		}
	}))
	defer app.Close()
	n.call(true, "publish", "demo", strings.TrimPrefix(app.URL, "http://127.0.0.1:"), "--on", "two")
	key.Store(Key(n.Node["two"], n.site()))
	if got := n.call(true, "tools", "demo"); !strings.Contains(got, "Find a book") || !strings.Contains(got, "minimum") {
		t.Fatal("missing review")
	}
	n.call(false, "call", "demo", "find")
	n.call(false, "tools", "demo", "--allow", "find", "--expect", "stale")
	n.call(true, "tools", "demo", "--allow", "find", "--allow", "all")
	s := n.site()
	if len(s.Tools) != 2 || s.Salt == "" {
		t.Fatal("approval not saved")
	}
	k := Key(n.Node["two"], s)
	key.Store(k)
	file := filepath.Join(t.TempDir(), "input")
	call := func(ok bool) string { return n.call(ok, "call", "demo", "find", "--data", file) }
	for _, data := range []string{`{}`, `[]`, `{"id":0}`, `{"id":2}{}`, `{"id":"abc"}`} {
		write(t, file, data)
		call(false)
	}
	write(t, file, `{"id":987654}`)
	if got := call(true); !strings.Contains(got, "example book") {
		t.Fatal("wrong answer")
	}
	description.Store("Find the latest book")
	if !strings.Contains(n.call(true, "tools", "demo"), "changed") || !strings.Contains(call(false), "changed") || calls.Load() != 1 {
		t.Fatal("ran a changed or invalid tool")
	}
	description.Store("Find a book")
	call(true) // rollback
	description.Store("A new lookup")
	n.call(true, "tools", "demo", "--allow", "find")
	call(true)
	if got := n.call(true, "call", "demo", "all"); len(got) > 101<<10 || !strings.Contains(got, "cut at 100 KB") {
		t.Fatal("did not limit the answer")
	}
	n.call(true, "tools", "demo", "--deny", "all")
	n.call(false, "call", "demo", "all")
	n.call(true, "set", "demo", "--who", "on")
	if s := n.site(); !s.Who || Key(n.Node["two"], s) != k {
		t.Fatal("who changed the key")
	}
	if !strings.Contains(n.call(false, "public", "demo"), "--who off") {
		t.Fatal("wrong public refusal")
	}
	// Warm backups and other site work must not serialize independent reads.
	host := n.hosts["two"]
	host.busy.Store("warm/demo", true)
	n.call(true, "tools", "demo")
	f, err := n.Node["one"].Newest(t.Context())
	must(t, err)
	s, err = Get(f, "demo")
	must(t, err)
	slow.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	done := make(chan error, 8)
	for range 8 {
		go func() {
			_, err := Call(ctx, n.Node["one"], f, s, "find", strings.NewReader(`{"id":987654}`))
			done <- err
		}()
	}
	for range 8 {
		select {
		case <-started:
		case err := <-done:
			t.Fatal("lookups did not run together", err)
		case <-ctx.Done():
			t.Fatal("lookups stalled")
		}
	}
	if !strings.Contains(n.call(false, "tools", "demo"), "Try again") {
		t.Fatal("missing lookup limit")
	}
	host.busy.Delete("warm/demo")
	// A switch can keep both the port and the version.
	n.call(true, "set", "demo", "--health", "/ready")
	select {
	case release <- struct{}{}:
	case <-ctx.Done():
		t.Fatal("deployment waited for a lookup")
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "just updated") {
		t.Fatal("accepted an answer from the old slot", err)
	}
	n.call(true, "stop", "demo")
	close(release)
	for range 7 {
		if err := <-done; err == nil || !strings.Contains(err.Error(), "just updated") {
			t.Fatal("accepted an answer from a stopped deployment", err)
		}
	}
	call(false)
	n.call(true, "tools", "demo", "--deny", "find")
	if len(n.site().Tools) != 0 || calls.Load() != 3+8 {
		t.Fatal("wrong approval or call count")
	}
	if !strings.Contains(logs.String(), "demo_find") || strings.Contains(logs.String(), "987654") || strings.Contains(logs.String(), "example book") || strings.Contains(logs.String(), k) {
		t.Fatal("unsafe or missing lookup log")
	}
}

func TestLookupBounds(t *testing.T) {
	good := Tool{"read", "Find a book", `{"type":"object"}`}
	for _, list := range [][]Tool{
		{good, good}, {{"bad-name", good.About, good.Input}}, {{strings.Repeat("a", 60), good.About, good.Input}},
		{{good.Name, "unsafe\ntext", good.Input}}, {{good.Name, strings.Repeat("ü", 501), good.Input}},
		{{good.Name, good.About, `{"type":"string"}`}}, {{good.Name, good.About, `{"type":"object","description":"\u001b"}`}},
		{{good.Name, good.About, `{"type":"object","$ref":"file:///unknown"}`}},
		{{good.Name, good.About, good.Input + strings.Repeat(" ", 8192)}},
	} {
		if checkTools("demo", list) == nil {
			t.Error("accepted invalid tools")
		}
	}
	key := node.NewKey()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.lynk/tools" {
			http.Redirect(w, r, "/elsewhere", 307)
			return
		}
		if r.URL.Path == "/elsewhere" {
			t.Error("followed a redirect")
		}
		io.WriteString(w, r.Header.Get("Authorization"))
	}))
	defer app.Close()
	for _, name := range []string{"", "find"} {
		if b, err := appRequest(t.Context(), app.URL, key, name, nil); err == nil || len(b) > 0 || strings.Contains(err.Error(), key) {
			t.Error("unsafe app response")
		}
	}
}

func TestReservedPath(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer up.Close()
	for _, h := range []route{{Target: up.URL}, {Target: up.URL, ID: "container"}, {Root: t.TempDir()}, {Forward: true, PublicName: "www.example.org", Target: up.URL}, {Target: up.URL, PublicName: "www.example.org", Password: "required"}} {
		for _, p := range []string{"/.lynk", "/.lynk/", "/.lynk/tools", "/%2elynk/", "//.lynk/", "/x/../.lynk/", "/x/%2e%2e/%2Elynk%2ftools", "/%252elynk/", "/\\.lynk/"} {
			w := httptest.NewRecorder()
			must(t, h.ServeHTTP(w, httptest.NewRequest("POST", "https://www.example.org"+p, nil), nil))
			if w.Code != 404 {
				t.Errorf("%s returned %d", p, w.Code)
			}
		}
	}
	for _, p := range []string{"/.lynkit", "/.well-known/test", "/x/.lynk/", "/?next=/.lynk/"} {
		w := httptest.NewRecorder()
		must(t, (route{Target: up.URL}).ServeHTTP(w, httptest.NewRequest("GET", "https://www.example.org"+p, nil), nil))
		if w.Code != 204 {
			t.Errorf("blocked %s", p)
		}
	}
}

func TestVisitor(t *testing.T) {
	n := testnet.New(t, "host", "jobs").Node["host"]
	f := n.Settings()
	s := WithSalt(Site{Name: "app", On: "host", Kind: "proxy", Port: 8501, Who: true})
	ip := "100.64.0.5"
	defer people.Delete(ip)
	got := make(chan *http.Request, 1)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got <- r; w.WriteHeader(204) }))
	defer app.Close()
	s.To = strings.TrimPrefix(app.URL, "http://")
	h := route{Home: n.Home, Who: s.Name, Target: app.URL}
	check := func(user, device string, want bool) {
		t.Helper()
		people.Store(ip, identity{user, device, time.Now().Add(time.Minute)})
		f.Data["sites/app.yaml"] = settings.Encode(s)
		must(t, node.WriteJSON(n.Data("settings.json"), f))
		req := httptest.NewRequest("GET", "https://app.example.org:8501/a%2Fb?x=1&x=2", nil)
		req.RemoteAddr = ip + ":1234"
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		for _, k := range []string{"X-Lynk-User", "X_Lynk-Sign", "x-lynk_device", "X_LYNK_TIME", "X_Lynk_User"} {
			req.Header[k] = []string{"fake"}
		}
		w := httptest.NewRecorder()
		must(t, h.ServeHTTP(w, req, nil))
		if w.Code != 204 {
			t.Fatal(w.Code)
		}
		r := <-got
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(strings.ReplaceAll(k, "_", "-")), "x-lynk-") && (!want || strings.Contains(k, "_")) {
				t.Error("unexpected identity header")
			}
		}
		if !want {
			return
		}
		stamp := r.Header.Get("X-Lynk-Time")
		secs, err := strconv.ParseInt(stamp, 10, 64)
		must(t, err)
		mac := hmac.New(sha256.New, []byte(Key(n, s)))
		io.WriteString(mac, strings.Join([]string{stamp, user, device, "GET", r.Host, r.RequestURI}, "\n"))
		if time.Since(time.Unix(secs, 0)) > 2*time.Second || r.Header.Get("X-Lynk-User") != user || r.Header.Get("X-Lynk-Device") != device || r.Header.Get("X-Lynk-Sign") != hex.EncodeToString(mac.Sum(nil)) || r.Header.Get("Upgrade") != "websocket" {
			t.Error("invalid identity or signature")
		}
	}
	check("reader", "desk", true)
	check("", "tagged", false)
	check("reader", "host", false)
	f.Data["runners/test.yaml"] = settings.Encode(settings.Runner{On: []string{"jobs"}})
	check("reader", "jobs", false)
	s.Public = true
	if validate(f, s) == nil {
		t.Error("allowed public identity")
	}
	check("reader", "desk", false)
	s.Public, s.Who = false, false
	check("reader", "desk", false)
	h.Who = ""
	check("reader", "desk", false)
}
