package site

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func write(t *testing.T, name, text string) { t.Helper(); must(t, node.WriteFile(name, []byte(text))) }

type network struct {
	*testnet.Net
	t     *testing.T
	hosts map[string]*manager
}

func setup(t *testing.T) *network {
	t.Helper()
	n := &network{testnet.New(t, "one", "two"), t, map[string]*manager{}}
	before := place
	oldReport := reportTrouble
	reportTrouble = func(context.Context, *node.Node, notify.Trouble) error { return nil }
	t.Cleanup(func() { reportTrouble = oldReport })
	t.Cleanup(func() { place = before })
	place = func(_ context.Context, _ *node.Node, need machine.Need) (machine.Choice, error) {
		on := need.Only
		if on == "" {
			on = "two"
		}
		return machine.Choice{Machine: on, Why: "room"}, nil
	}
	for _, name := range []string{"one", "two"} {
		n.Start(name, func(d *node.Daemon) {
			m := &manager{Daemon: d, told: Told{}}
			n.hosts[name] = m
			d.Mux.HandleFunc("POST /site/do", m.handle)
			d.Mux.HandleFunc("/site/copy/{name}", m.copy)
		})
	}
	t.Setenv("LYNK_HOME", n.Node["one"].Home)
	return n
}
func (n *network) call(ok bool, args ...string) string {
	n.t.Helper()
	var b bytes.Buffer
	code := cli.Commands(Commands()).Main(n.t.Context(), append([]string{"site"}, args...), strings.NewReader(""), &b, &b)
	if (code == 0) != ok {
		n.t.Fatalf("unexpected exit %d for %s: %s", code, args[0], b.String())
	}
	return b.String()
}
func (n *network) site() Site {
	n.t.Helper()
	f, e := n.Node["one"].Newest(n.t.Context())
	must(n.t, e)
	s, e := Get(f, "demo")
	must(n.t, e)
	return s
}
func TestPublishKeepRollback(t *testing.T) {
	n := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "one")
	n.call(true, "publish", "demo", dir, "--dry-run")
	if len(All(n.Node["one"].Settings())) != 0 {
		t.Fatal("dry run wrote settings")
	}
	n.call(true, "publish", "demo", dir)
	s := n.site()
	if s.On != "two" || s.Version != 1 || time.Until(s.Until) < 6*24*time.Hour {
		t.Fatal("wrong placement or lifetime")
	}
	n.call(true, "keep", "demo", "--days", "30")
	if Address(n.Node["one"].Settings(), s) != Address(n.Node["one"].Settings(), n.site()) {
		t.Fatal("keep moved private address")
	}
	n.call(false, "keep", "demo", "--days", "91")
	_, e := n.Node["one"].Save(t.Context(), "test", "domain", func(f settings.Files) (map[string]string, error) {
		g := f.Network()
		g.Domain = "example.org"
		g.Gateway = "one"
		g.Route = "port"
		return map[string]string{"network.yaml": settings.Encode(g)}, nil
	})
	must(t, e)
	n.call(true, "public", "demo", "--password")
	n.call(false, "set", "demo", "--who", "on")
	hashed := n.site().Password
	n.call(true, "keep", "demo")
	if hashed == "" || n.site().Password != hashed || !n.site().Until.IsZero() {
		t.Fatal("keep lost password or expiry")
	}
	write(t, filepath.Join(dir, "index.html"), "two")
	n.call(true, "publish", "demo", dir)
	if n.site().Version != 2 || n.site().Password != hashed || !n.site().Public {
		t.Fatal("republish changed access")
	}
	n.call(true, "rollback", "demo", "1")
	var live deployment
	must(t, read(n.Node["two"].Data("sites", "demo", "live.json"), &live))
	if string(fileBytes(filepath.Join(live.Root, "index.html"))) != "one" {
		t.Fatal("wrong rollback")
	}
	n.call(false, "publish", "demo", dir, "--health", "/missing")
	if n.site().Version != 1 {
		t.Fatal("failed candidate took over")
	}
	j := n.hosts["two"].lock("demo")
	n.call(false, "publish", "demo", dir)
	j.unlock()
	open := func() bool {
		b, e := config(n.Node["one"])
		must(t, e)
		return bytes.Contains(b, []byte("demo.example.org"))
	}
	if !open() {
		t.Fatal("the gateway does not serve a public site")
	}
	n.call(true, "private", "demo")
	if n.site().Public || open() {
		t.Fatal("a private site is still public")
	}
	n.call(true, "stop", "demo")
	n.call(true, "start", "demo")
	n.call(true, "show", "demo")
	n.call(true, "list")
}
func TestDataAndMove(t *testing.T) {
	n := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "app")
	n.call(true, "publish", "demo", dir, "--to", "one", "--copies", "2")
	path := n.Node["two"].Data("sites", "demo")
	write(t, filepath.Join(path, "data", "notes"), "first")
	env := filepath.Join(t.TempDir(), "env")
	value := rand.Text()
	write(t, env, "APP_TOKEN="+value)
	out := n.call(true, "env", "demo", env)
	if strings.Contains(out, value) || !strings.Contains(out, "APP_TOKEN") {
		t.Fatal("env output")
	}
	for range 3 {
		n.call(true, "backup", "demo")
	}
	store := n.Node["one"].Data("site-backups", "demo")
	copies := backups(store)
	if len(copies) != 2 {
		t.Fatal("retention")
	}
	first, e := os.Stat(recordPath(filepath.Join(store, copies[0], "data"), "", "notes"))
	must(t, e)
	next, e := os.Stat(recordPath(filepath.Join(store, copies[1], "data"), "", "notes"))
	must(t, e)
	if !os.SameFile(first, next) {
		t.Fatal("unchanged files not linked")
	}
	write(t, filepath.Join(path, "data", "notes"), "second")
	n.call(true, "restore", "demo")
	if string(fileBytes(filepath.Join(path, "data", "notes"))) != "first" {
		t.Fatal("restore lost data")
	}
	n.call(true, "move", "demo", "one")
	target := n.Node["one"].Data("sites", "demo")
	if n.site().On != "one" || string(fileBytes(filepath.Join(target, "data", "notes"))) != "first" || exists(filepath.Join(path, "env")) {
		t.Fatal("incomplete move")
	}
	info, e := os.Stat(filepath.Join(target, "env"))
	must(t, e)
	if info.Mode().Perm() != 0600 {
		t.Fatal("env permissions")
	}
	n.call(true, "rm", "demo")
	if !exists(filepath.Join(target, "data", "notes")) {
		t.Fatal("removed data")
	}
}
func TestScanAndArchive(t *testing.T) {
	dir := t.TempDir()
	for _, file := range []string{"index.html", "secret.key", "sub/.env.test", "ignored", "sub/cache", "ok"} {
		write(t, filepath.Join(dir, file), "item")
	}
	write(t, filepath.Join(dir, ".gitignore"), "ignored\n")
	write(t, filepath.Join(dir, ".dockerignore"), "sub/cache\n")
	src, e := scan(t.Context(), dir, nil)
	must(t, e)
	r := src.stream()
	defer r.Close()
	dest := t.TempDir()
	must(t, extract(r, dest, false))
	for _, file := range []string{"secret.key", "sub/.env.test", "ignored", "sub/cache"} {
		if exists(filepath.Join(dest, file)) {
			t.Fatal(file)
		}
	}
	if !exists(filepath.Join(dest, "ok")) {
		t.Fatal("missing file")
	}
	bad := archive(func(tw *tar.Writer) error { return tw.WriteHeader(&tar.Header{Name: "../escape"}) })
	defer bad.Close()
	if extract(bad, dest, false) == nil {
		t.Fatal("accepted escape")
	}
}
func TestGateway(t *testing.T) {
	n := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "hello")
	l, e := net.Listen("tcp", testnet.Address(t))
	must(t, e)
	port := l.Addr().(*net.TCPAddr).Port
	other, e := net.Listen("tcp", testnet.Address(t))
	must(t, e)
	l.Close()
	other.Close()
	s := Site{Name: "demo", Kind: "static", Port: port, On: "two", Version: 1}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "proxied "+r.URL.Path)
	}))
	defer upstream.Close()
	proxy := Site{Name: "app", Kind: "proxy", Port: other.Addr().(*net.TCPAddr).Port, On: "two", Version: 1, To: strings.TrimPrefix(upstream.URL, "http://")}
	host := n.Node["two"]
	_, e = host.Save(t.Context(), "test", "gateway", func(f settings.Files) (map[string]string, error) {
		return map[string]string{"sites/demo.yaml": settings.Encode(s), "sites/app.yaml": settings.Encode(proxy)}, nil
	})
	must(t, e)
	must(t, node.WriteJSON(host.Data("sites", "demo", "live.json"), deployment{Version: 1, Root: dir}))
	must(t, node.WriteJSON(host.Data("sites", "app", "live.json"), deployment{Version: 1, Target: upstream.URL}))
	n.Wait("the sites on two", func() bool { return len(host.Settings().Names("sites")) == 2 })
	b, e := config(host)
	must(t, e)
	if bytes.Contains(b, []byte(":80\"")) || !bytes.Contains(b, []byte("disable_redirects")) {
		t.Fatal("unsafe listener")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	must(t, caddy.Load(b, false))
	defer caddy.Stop()
	// Exercise the embedded handler over a disposable plaintext listener.
	var cfg object
	must(t, json.Unmarshal(b, &cfg))
	servers := cfg["apps"].(object)["http"].(object)["servers"].(object)
	for _, v := range servers {
		v.(object)["automatic_https"] = object{"disable": true}
	}
	b, e = json.Marshal(cfg)
	must(t, e)
	must(t, caddy.Load(b, false))
	req, _ := http.NewRequest("GET", "http://"+local(port), nil)
	req.Host = host.Me().Host
	// Caddy closes the old listeners, here with TLS, a moment after a change. A visitor in that moment has to ask again.
	ask := func() (resp *http.Response) {
		n.Wait("an answer from the gateway", func() bool {
			if resp, e = probe.Do(req); e == nil && resp.StatusCode == 400 {
				resp.Body.Close()
				return false
			}
			return e == nil
		})
		return
	}
	resp := ask()
	defer resp.Body.Close()
	body, e := io.ReadAll(resp.Body)
	must(t, e)
	if string(body) != "hello" {
		t.Fatalf("gateway response %d", resp.StatusCode)
	}
	req.URL.Host, req.URL.Path = local(proxy.Port), "/check"
	resp = ask()
	defer resp.Body.Close()
	body, e = io.ReadAll(resp.Body)
	must(t, e)
	if string(body) != "proxied /check" {
		t.Fatalf("gateway proxy response %d", resp.StatusCode)
	}
}
func TestForwardedAddress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.Header.Get("X-Forwarded-For")) }))
	defer srv.Close()
	req := httptest.NewRequest("POST", "https://example.org/", nil)
	req.RemoteAddr = "100.88.2.4:12345"
	req.Header.Set("X-Forwarded-For", "100.77.2.4")
	w := httptest.NewRecorder()
	must(t, (route{Target: srv.URL, Control: true}).ServeHTTP(w, req, nil))
	if w.Body.String() != "100.88.2.4" {
		t.Fatal("spoofed address")
	}
	req.Header.Set("X-Lynk-Site", "demo.example.org")
	w = httptest.NewRecorder()
	must(t, (route{Target: srv.URL, Control: true}).ServeHTTP(w, req, nil))
	if w.Code != 404 {
		t.Fatal("public access to controls")
	}
}
func TestControlCookies(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Set-Cookie", "own=1; Path=/")
		w.Header().Add("Set-Cookie", "t3_session_ab=stolen; Path=/")
		io.WriteString(w, r.Header.Get("Cookie"))
	}))
	defer srv.Close()
	for control, want := range map[bool][2]string{false: {`own="a b"; x=y=z`, "1"}, true: {`own="a b"; __Host-lynk=k; t3_session_ab=s; x=y=z`, "2"}} {
		req := httptest.NewRequest("GET", "https://example.org/", nil)
		req.Header.Set("Cookie", `own="a b"; __Host-lynk=k; t3_session_ab=s; x=y=z`)
		w := httptest.NewRecorder()
		must(t, (route{Target: srv.URL, Control: control}).ServeHTTP(w, req, nil))
		if got := w.Body.String(); got != want[0] || fmt.Sprint(len(w.Header().Values("Set-Cookie"))) != want[1] {
			t.Fatal(control, got, w.Header())
		}
	}
}

func TestExpiryAndMount(t *testing.T) {
	n := setup(t)
	dir := t.TempDir()
	host := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "app")
	write(t, filepath.Join(host, "record"), "data")
	n.call(true, "publish", "demo", dir, "--on", "one", "--data", host+":/records")
	m := n.hosts["one"]
	s := n.site()
	save := func() {
		t.Helper()
		_, e := m.Save(t.Context(), "test", "time", func(settings.Files) (map[string]string, error) {
			return map[string]string{"sites/demo.yaml": settings.Encode(s)}, nil
		})
		must(t, e)
	}
	inspect := func() { t.Helper(); j := m.lock("demo"); defer j.unlock(); j.inspect(t.Context(), s) }
	s.WaitFor = []string{t.TempDir()}
	save()
	inspect()
	if m.told["demo"].State != "waiting" {
		t.Fatal("served without required disk")
	}
	s.WaitFor = nil
	s.Until = time.Now().Add(-24 * time.Hour)
	save()
	inspect()
	if n.site().Stopped.IsZero() || m.told["demo"].State != "stopped" {
		t.Fatal("expired site still live")
	}
	data := m.Data("sites", "demo", "data", "record")
	write(t, data, "retained")
	s.Until = time.Now().AddDate(0, 0, -15)
	save()
	inspect()
	if !exists(data) || !exists(filepath.Join(host, "record")) {
		t.Fatal("wrong expiry cleanup")
	}
	if len(All(m.Settings())) != 1 {
		t.Fatal("expiry forgot protected data")
	}
}
func TestMoveToOccupiedMachine(t *testing.T) {
	n := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "app")
	n.call(true, "publish", "demo", dir)
	path := n.Node["one"].Data("sites", "demo", "data", "record")
	write(t, path, "existing")
	n.call(false, "move", "demo", "one")
	if !active(n.site()) || n.site().On != "two" || string(fileBytes(path)) != "existing" {
		t.Fatal("unsuccessful move changed a site")
	}
}
func TestStack(t *testing.T) {
	slow(t)
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("needs Docker Compose")
	}
	n := testnet.New(t, "node").Node["node"]
	dir := t.TempDir()
	db, files := t.TempDir(), t.TempDir()
	write(t, filepath.Join(dir, "compose.yml"), "services:\n  db:\n    image: db\n    volumes: ["+db+":/db]\n  cache:\n    image: cache\n  app:\n    image: files\n    ports: ['127.0.0.1:8000:80']\n    volumes: ["+files+":/files]\n    depends_on:\n      db:\n        condition: service_healthy\n")
	src, e := scan(t.Context(), dir, nil)
	must(t, e)
	s := Site{Name: "docs", Data: []Folder{{Host: db, Inside: "/db"}, {Host: files, Inside: "/files"}}}
	_, e = detect(t.Context(), n, &s, src)
	must(t, e)
	if s.Service != "app" || s.Inner != 80 || len(s.Data) != 2 {
		t.Fatal("missing stack details")
	}
	doc, e := manifest(t.Context(), n, &s, dir, "v1")
	must(t, e)
	app := doc["services"].(object)["app-v1"].(object)
	if app["ports"].([]string)[0] != "127.0.0.1::80" || len(app["volumes"].([]any)) != 1 || app["depends_on"].(object)["db-v1"] == nil {
		t.Fatal("lost dependency or exposed database")
	}
	if safeMount(n, n.Config()) == nil {
		t.Fatal("allowed config mount")
	}
	for _, p := range []int{8444, 8445, 8940, 8941, 8942, 8943, 2019} {
		if sitePort(p) {
			t.Fatal("allowed a control port")
		}
	}
}
func TestAskerAndWho(t *testing.T) {
	n := testnet.New(t, "one").Node["one"]
	req := httptest.NewRequest("GET", "https://example.org/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-For", "100.81.2.4")
	if _, _, err := Asker(n, req); err == nil {
		t.Fatal("accepted an unsigned request")
	}
	req.Header.Set("X-Lynk-Gateway", PageToken(n.Key))
	ip, hosts, e := Asker(n, req)
	must(t, e)
	if ip != "100.81.2.4" || hosts {
		t.Fatal("wrong asker")
	}
	req.Header.Set("X-Lynk-Gateway", PageToken(n.Key))
	req.Header.Set("X-Forwarded-For", "100.81.2.4, 100.81.2.3")
	if _, _, err := Asker(n, req); err == nil {
		t.Fatal("accepted ambiguous address")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "tailscale")
	write(t, path, "#!/bin/sh\necho '{\"Node\":{\"Name\":\"box.example.ts.net.\"},\"UserProfile\":{\"LoginName\":\"reader\"}}'\n")
	must(t, os.Chmod(path, 0700))
	t.Setenv("PATH", dir)
	people.Delete(ip)
	defer people.Delete(ip)
	for range 2 {
		login, dev, err := Who(t.Context(), ip)
		must(t, err)
		if dev != "box" || login != "reader" {
			t.Fatal("wrong device")
		}
		os.Remove(path)
	}
}

func TestGatewayHeaders(t *testing.T) {
	n := testnet.New(t, "one").Node["one"]
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, cookieErr := r.Cookie("__Host-lynk")
		if r.URL.Path == "/page" {
			ip, _, err := Asker(n, r)
			if err != nil || ip != "100.64.0.1" || cookieErr != nil {
				t.Error("page did not receive authenticated gateway request")
			}
		} else if r.Header.Get("X-Lynk-Gateway") != "" || cookieErr == nil {
			t.Error("page credentials forwarded to site")
		}
		if _, err := r.Cookie("theme"); err != nil {
			t.Error("lost site cookie")
		}
		w.WriteHeader(204)
	}))
	defer upstream.Close()
	for _, path := range []string{"/page", "/site"} {
		h := route{Target: upstream.URL}
		if path == "/page" {
			h.Control = true
			h.PageToken = PageToken(n.Key)
		}
		req := httptest.NewRequest("GET", "https://example.test"+path, nil)
		req.RemoteAddr = "100.64.0.1:12345"
		req.Header.Set("X-Forwarded-For", "100.64.0.2")
		req.Header.Set("X-Lynk-Gateway", PageToken(node.NewKey()))
		req.AddCookie(&http.Cookie{Name: "__Host-lynk", Value: node.NewKey()})
		req.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
		w := httptest.NewRecorder()
		if err := h.ServeHTTP(w, req, nil); err != nil || w.Code != 204 {
			t.Fatal("proxy failed")
		}
	}
}

func TestSetStartupWait(t *testing.T) {
	n := setup(t)
	publishFixture(t, n, "one")
	n.call(true, "set", "demo", "--wait", "45m")
	n.call(false, "set", "demo", "--wait", "-1m")
	if s := n.site(); s.Wait != "45m" || s.startupWait() != 45*time.Minute {
		t.Fatal(s.Wait)
	}
}

// The program inside a container is often not root. It must get into the folders LYNK makes, even under a closed umask.
func TestContainerUserCanEnter(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0077))
	dir := t.TempDir()
	host := filepath.Join(dir, "data", "db")
	must(t, openFolder(host))
	r := archive(func(tw *tar.Writer) error {
		return errors.Join(tw.WriteHeader(&tar.Header{Name: "app/server/main.ts", Mode: 0644, Size: 1}), func() error { _, e := tw.Write([]byte("x")); return e }())
	})
	defer r.Close()
	code := filepath.Join(dir, "code")
	must(t, extract(r, code, false))
	for path, want := range map[string]os.FileMode{host: 0755, filepath.Dir(host): 0755, code: 0755, code + "/app/server": 0755, code + "/app/server/main.ts": 0644} {
		if st, e := os.Stat(path); e != nil || st.Mode().Perm() != want {
			t.Error(path, st.Mode(), e)
		}
	}
}

func TestHookGateway(t *testing.T) {
	n := testnet.New(t, "hub", "edge").Node["edge"]
	f := n.Settings()
	g := f.Network()
	g.Gateway, g.Domain = "edge", "example.org"
	h := settings.Hook{Name: "receive", ID: "one", Via: "domain", On: "edge", Verify: "url", Command: "true"}
	f.Data["hooks/receive.yaml"] = settings.Encode(h)
	f.Data["hooks/receive.md"] = "When something arrives, run this test command. Check the logs and repeat the delivery if any step fails."
	servers := func() object {
		t.Helper()
		f.Data["network.yaml"] = settings.Encode(g)
		must(t, node.WriteJSON(n.Data("settings.json"), f))
		next, err := node.OpenAt(n.Home)
		must(t, err)
		b, err := config(next)
		must(t, err)
		var cfg object
		must(t, json.Unmarshal(b, &cfg))
		return cfg["apps"].(object)["http"].(object)["servers"].(object)
	}
	for _, route := range []string{"port", "tunnel"} {
		g.Route = route
		cfg := servers()
		public := cfg["public"].(object)
		expected := ":443"
		if route == "tunnel" {
			expected = local(tunnelPort)
		}
		if public["listen"].([]any)[0] != expected || !hasPublic(f) {
			t.Fatal("missing public hooks listener")
		}
		for key, host := range map[string]string{"public": "hooks.example.org", "private8446": n.Me().Host} {
			srv := cfg[key].(object)
			routes := srv["routes"].([]any)
			rule := routes[0].(object)
			hosts := rule["match"].([]any)[0].(object)["host"].([]any)
			handler := rule["handle"].([]any)[0].(object)
			if len(routes) != 1 || len(hosts) != 1 || hosts[0] != host || handler["Hooks"] != true || handler["Target"] != "" || handler["Home"] != n.Home {
				t.Fatal("wrong hook listener", key)
			}
		}
	}
	must(t, f.Valid([]string{"network.yaml", "hooks/receive.yaml"}))
	s := Site{Kind: "static", Port: 8501, On: "hub", Public: true}
	for _, name := range []string{"hooks", "custom"} {
		s.Name = name
		if name == "custom" {
			s.Host = "hooks.example.org"
		}
		file := "sites/" + name + ".yaml"
		f.Data[file] = settings.Encode(s)
		for _, path := range []string{file, "network.yaml", "hooks/receive.yaml"} {
			if e := f.Valid([]string{path}); e == nil || !strings.Contains(e.Error(), "hooks.example.org") {
				t.Fatal("did not prevent shared public address", path, e)
			}
		}
		public := servers()["public"].(object)
		routes := public["routes"].([]any)
		if len(routes) != 1 || routes[0].(object)["handle"].([]any)[0].(object)["Forward"] != true {
			t.Fatal("existing site lost its address")
		}
		delete(f.Data, file)
	}
	h.Via = "funnel"
	h.On = "hub"
	f.Data["hooks/receive.yaml"] = settings.Encode(h)
	g.Funnel = &settings.Funnel{On: "edge", Port: 443}
	if cfg := servers(); cfg["public"] != nil || cfg["private8446"] != nil {
		t.Fatal("a remote Funnel hook created a Caddy route")
	}
	must(t, f.Valid([]string{"network.yaml"}))
	g.Route = "port"
	f.Data["network.yaml"] = settings.Encode(g)
	if e := f.Valid([]string{"network.yaml"}); e == nil || !strings.Contains(e.Error(), "443") {
		t.Fatal("Funnel port conflict", e)
	}
	g.Gateway = "hub"
	f.Data["network.yaml"] = settings.Encode(g)
	must(t, f.Valid([]string{"network.yaml"}))
	for _, port := range []int{8446, 8944} {
		s := Site{Name: "app", Kind: "static", On: "edge", Port: port}
		if validate(f, s) == nil {
			t.Fatal("reserved site listener", port)
		}
		s.Kind, s.Port, s.To = "proxy", 8501, local(port)
		if validate(f, s) == nil {
			t.Fatal("reserved site target", port)
		}
	}
}
