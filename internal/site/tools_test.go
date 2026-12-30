package site

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

func TestLookupBounds(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
