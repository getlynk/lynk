package page

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/artifact"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/site"
	"github.com/getlynk/lynk/internal/testnet"
)

func fixture(t *testing.T) *page {
	n := testnet.New(t, "hub", "away")
	p := newPage(node.NewDaemon(n.Node["hub"]))
	p.ctx = t.Context()
	p.join = nil
	p.origin, p.content = "https://hub.test:8445", "https://hub.test:8444"
	p.asker = func(*node.Node, *http.Request) (string, bool, error) { return "100.64.0.1", false, nil }
	p.who = func(context.Context, string) (string, string, error) { return "reader", "", nil }
	return p
}

func TestOrigins(t *testing.T) {
	t.Parallel()
	checkCardParents(t)
	p := fixture(t)
	mock := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	page, content := p.handlers(&artifact.Service{API: mock, Content: mock})
	check := func(h http.Handler, r *http.Request, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d", r.Method, r.URL.Path, w.Code, want)
		}
		return w
	}
	get := func() *http.Request { return httptest.NewRequest("GET", p.origin+"/api/state", nil) }
	if w := check(page, get(), 200); w.Header().Get("Content-Security-Policy") == "" {
		t.Error("missing policy")
	}
	check(page, httptest.NewRequest("GET", p.content+"/api/state", nil), 421)
	check(content, httptest.NewRequest("GET", p.content+"/api/state", nil), 404)
	check(content, httptest.NewRequest("GET", p.content+"/c/sample/doc", nil), 204)
	check(page, httptest.NewRequest("GET", p.origin+"/c/sample/doc", nil), 404)
	r := get()
	r.URL.Path = "/a/sample"
	r.Header.Set("Accept", "text/markdown, text/html;q=0.5")
	check(page, r, 204)
	r.Header.Set("Accept", "text/markdown;q=0.2, text/html")
	check(page, r, 200)
	r = get()
	r.Host = "another.test"
	check(page, r, 421)
	r = get()
	r.Header.Set("Origin", p.content)
	check(page, r, 403)
	r = get()
	r.Header.Set("Sec-Fetch-Site", "same-site")
	check(page, r, 403)
	r.Header.Set("Sec-Fetch-Dest", "iframe")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	check(page, r, 403)
	r.URL.Path = "/e/sample"
	if check(page, r, 204).Header().Get("X-Frame-Options") != "" {
		t.Error("T3 embed blocked")
	}
	r = httptest.NewRequest("POST", p.origin+"/api/seen", nil)
	check(page, r, 403)
	r.Header.Set("X-Lynk", "1")
	check(page, r, 403)
	r.Header.Set("Origin", p.content)
	check(page, r, 403)
	r.Header.Set("Origin", p.origin)
	check(page, r, 204)
	ip := "100.64.0.2"
	p.asker = func(*node.Node, *http.Request) (string, bool, error) { return ip, true, nil }
	check(page, get(), 403)
	r = get()
	r.Header.Set("Authorization", "Bearer "+p.d.Key)
	check(page, r, 200)
	ticket := p.ticket()
	use := func() *http.Request {
		r := httptest.NewRequest("POST", p.origin+"/api/open", strings.NewReader(ticket))
		r.Header.Set("Origin", p.origin)
		r.Header.Set("X-Lynk", "1")
		return r
	}
	c := check(page, use(), 204).Result().Cookies()[0]
	if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatal("cookie attributes")
	}
	check(page, use(), 403)
	r = get()
	r.AddCookie(c)
	check(page, r, 200)
	ip = "100.64.0.3"
	check(page, r, 403)
}

func testServer(t *testing.T) *httptest.Server {
	t.Helper()
	l, err := net.Listen("tcp", testnet.Address(t))
	if err != nil {
		t.Fatal(err)
	}
	return &httptest.Server{Listener: l, Config: &http.Server{}}
}

func TestStreams(t *testing.T) {
	t.Parallel()
	p := fixture(t)
	srv := testServer(t)
	p.origin = "http://" + srv.Listener.Addr().String()
	srv.Config.Handler, _ = p.handlers(nil)
	srv.Start()
	defer srv.Close()
	client := &http.Client{Timeout: 4 * time.Second}
	events, err := client.Get(p.origin + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer events.Body.Close()
	scanner := bufio.NewScanner(events.Body)
	if !scanner.Scan() || !strings.HasPrefix(scanner.Text(), "data: ") {
		t.Fatal("no initial event")
	}
	p.d.Tell("machine", map[string]int{"cores": 12})
	if !scanner.Scan() || !scanner.Scan() || !strings.Contains(scanner.Text(), `"cores":12`) || !strings.Contains(scanner.Text(), `"fixes":[`) || !strings.Contains(scanner.Text(), `"code":"machine_away"`) {
		t.Fatal("missing change")
	}
	post := func(machine string) *http.Response {
		req, _ := http.NewRequest("POST", p.origin+"/api/run", strings.NewReader(`{"machine":"`+machine+`","argv":["machine","list"],"stdin":"input"}`))
		req.Header.Set("Origin", p.origin)
		req.Header.Set("X-Lynk", "1")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	release := make(chan struct{})
	p.run = func(ctx context.Context, m string, c node.Call, in io.Reader, out, errs io.Writer) (int, error) {
		b, _ := io.ReadAll(in)
		if m != "hub" || string(b) != "input" || strings.Join(c.Argv, " ") != "machine list" {
			t.Error("wrong call")
		}
		io.WriteString(out, "first")
		select {
		case <-release:
		case <-ctx.Done():
			t.Error("disconnected")
			return 1, nil
		}
		io.WriteString(errs, "last")
		return 3, nil
	}
	res := post("away")
	res.Body.Close()
	if res.StatusCode != 503 || len(p.jobs) != 0 || !strings.Contains(res.Header.Get("X-Lynk-Problem"), "lynk machine list") {
		t.Fatal("accepted an order for an away machine")
	}
	p.picture = func(_ context.Context, _ *node.Node, on, name string) ([]byte, error) {
		return []byte(on + " " + name), nil
	}
	for on, want := range map[string]int{"hub": 200, "away": 502, "elsewhere.example:80": 502} { // the network key never goes there
		res, err := client.Get(p.origin + "/api/simulator/" + on + "/phone")
		if err != nil {
			t.Fatal(err)
		}
		if res.Body.Close(); res.StatusCode != want {
			t.Fatal(on, res.StatusCode)
		}
	}
	res = post("")
	defer res.Body.Close()
	var id struct{ ID string }
	var f frame
	dec := json.NewDecoder(res.Body)
	if dec.Decode(&id) != nil || dec.Decode(&f) != nil || f.Out != "first" {
		t.Fatal("missing first frame")
	}
	res.Body.Close()
	close(release)
	res, err = client.Get(p.origin + "/api/run/" + id.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || !strings.Contains(string(data), "first") || !strings.Contains(string(data), "last") || !strings.Contains(string(data), `"exit":3`) {
		t.Fatal("missing replay", err)
	}
	checkOneTimeOutput(t)
}

func checkOneTimeOutput(t *testing.T) {
	t.Helper()
	p := fixture(t)
	p.looks = func() map[string]node.Look { return map[string]node.Look{"hub": {}} }
	p.run = func(_ context.Context, _ string, _ node.Call, _ io.Reader, out, _ io.Writer) (int, error) {
		io.WriteString(out, "<b>one delivery</b>")
		return 0, nil
	}
	h, _ := p.handlers(nil)
	for _, cmd := range []string{
		"hook add report --readme - -- ./report", "hook set report --new-secret",
		"hook show report --id one", "hook show report --id=one", "hook logs report --id one",
		"task run draft --wait", "task show draft --key one",
		"hook run report --id one", "cron logs report", "site set report --password", "admin settings network.yaml",
		"site call report counts", "site tools report",
	} {
		body, _ := json.Marshal(order{Argv: strings.Fields(cmd)})
		r := httptest.NewRequest("POST", p.origin+"/api/run", strings.NewReader(string(body)))
		r.Header.Set("Origin", p.origin)
		r.Header.Set("X-Lynk", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		dec := json.NewDecoder(w.Body)
		var id struct{ ID string }
		var f frame
		if w.Code != 200 || dec.Decode(&id) != nil || id.ID == "" || dec.Decode(&f) != nil || f.Out != "<b>one delivery</b>" {
			t.Fatalf("%s did not deliver the original text", cmd)
		}
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", p.origin+"/api/run/"+id.ID, nil))
		if w.Code != 404 || len(p.jobs) != 0 || len(p.snapshot()["jobs"].([]summary)) != 0 {
			t.Errorf("%s was kept", cmd)
		}
	}
}

func TestForwarding(t *testing.T) {
	t.Parallel()
	p := fixture(t)
	p.join = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.RemoteAddr != "100.64.0.1:0" || r.Header.Get("X-Forwarded-For") != "100.64.0.1" {
			t.Error("join did not get verified address")
		}
		w.WriteHeader(204)
	})
	p.who = func(_ context.Context, ip string) (string, string, error) {
		if ip != "100.64.0.1" {
			t.Error("wrong whois address")
		}
		return "reader", "", nil
	}
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Tailscale-User-Login") != "reader" {
			t.Error("unverified login")
		}
		w.WriteHeader(204)
	})
	h, _ := p.handlers(&artifact.Service{API: api})
	for _, path := range []string{"/api/join", "/api/seen"} {
		r := httptest.NewRequest("POST", p.origin+path, nil)
		r.Header.Set("X-Lynk", "1")
		r.Header.Set("Origin", p.origin)
		r.Header.Set("Tailscale-User-Login", "other")
		r.Header.Set("X-Forwarded-For", "100.64.0.222")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 204 || r.RemoteAddr == "100.64.0.1:0" {
			t.Fatal("forwarding failed")
		}
	}
}

func TestGateway(t *testing.T) {
	t.Parallel()
	p := fixture(t)
	f := p.d.Settings()
	f.Data = maps.Clone(f.Data)
	f.Data["machines/hub.yaml"] = settings.Encode(settings.Machine{Address: "100.64.0.1", Host: "hub.test"})
	f.Data["sites/demo.yaml"] = settings.Encode(site.Site{On: "hub"})
	if err := node.WriteJSON(p.d.Data("settings.json"), f); err != nil {
		t.Fatal(err)
	}
	n, err := node.OpenAt(p.d.Home)
	if err != nil {
		t.Fatal(err)
	}
	p.d = node.NewDaemon(n)
	p.asker = site.Asker
	h, _ := p.handlers(nil)
	for _, proof := range []string{"", site.PageToken(node.NewKey())} {
		r := httptest.NewRequest("POST", p.origin+"/api/run", nil)
		r.RemoteAddr = "127.0.0.1:10000"
		r.Header.Set("Origin", p.origin)
		r.Header.Set("X-Lynk", "1")
		r.Header.Set("X-Forwarded-For", "100.64.0.2")
		r.Header.Set("X-Lynk-Gateway", proof)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal("accepted request without gateway proof")
		}
	}
	for _, tc := range []struct {
		peer, client string
		want         int
	}{
		{"127.0.0.1", "100.64.0.1", 403},
		{"127.0.0.1", "100.64.0.2", 200},
		{"127.0.0.1", "100.64.0.2, 100.64.0.1", 403},
		{"100.64.0.1", "100.64.0.2", 403},
	} {
		r := httptest.NewRequest("GET", p.origin+"/", nil)
		r.RemoteAddr = tc.peer + ":10000"
		r.Header.Set("X-Forwarded-For", tc.client)
		r.Header.Set("X-Lynk-Gateway", site.PageToken(n.Key))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s via %s: got %d, want %d", tc.client, tc.peer, w.Code, tc.want)
		}
	}
}

func TestDetachedUpdate(t *testing.T) {
	w := testnet.New(t, "hub", "two")
	started := make(chan string, 4)
	install := func(d *node.Daemon) {
		id := strings.Repeat("a", 32)
		d.Mux.HandleFunc("POST /machine/update", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Connection", "close")
			if !r.URL.Query().Has("back") {
				t.Error("missing --back")
			}
			started <- d.Name
			node.Reply(w, map[string]any{"ID": id})
		})
		d.Mux.HandleFunc("GET /machine/update/"+id, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Connection", "close")
			node.Reply(w, map[string]any{"ID": id, "Done": true, "Text": "Installed previous on " + d.Name})
		})
	}
	hub := w.Start("hub", install)
	w.Start("two", install)
	old := updatePoll
	updatePoll = 5 * time.Millisecond
	defer func() { updatePoll = old }()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var out strings.Builder
	code, err := pageRunner(hub)(ctx, "hub", node.Call{Argv: []string{"admin", "update", "--all", "--back"}}, nil, &out, &out)
	if err != nil || code != 0 || len(started) != 2 || <-started != "two" || <-started != "hub" || strings.Count(out.String(), "Installed previous") != 2 {
		t.Errorf("update failed or hub was not last: %d, %v, %s", code, err, out.String())
	}
}
func checkCardParents(t *testing.T) {
	t.Helper()
	p := fixture(t)
	p.files = demoData(p, false).settings
	service, id := demoArtifact(t, p)
	p.who = func(context.Context, string) (string, string, error) { return "demo", "", nil }
	h, _ := p.handlers(service)
	r := httptest.NewRequest("GET", p.origin+"/e/"+id, nil)
	r.Header.Set("Sec-Fetch-Dest", "iframe")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "parent.postMessage") || !strings.Contains(w.Body.String(), `data-parents="https://away.example.test https://hub.example.test https://studio.example.test"`) {
		t.Errorf("card did not receive T3 origins (%d)", w.Code)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.HasSuffix(csp, "frame-ancestors https://away.example.test https://hub.example.test https://studio.example.test") {
		t.Errorf("wrong parents: %s", csp)
	}
}
