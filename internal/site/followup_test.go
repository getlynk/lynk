package site

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

func TestGatewaySurvivesWriteFailure(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	n := testnet.New(t, "one", "two").Node["two"]
	must(t, os.MkdirAll(n.State("listeners.json"), 0700))
	var log bytes.Buffer
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	must(t, runGateway(&cli.Ctx{Context: ctx, Node: n, Log: &log}))
	if ctx.Err() == nil || !strings.Contains(log.String(), "cannot write gateway status") {
		t.Fatal("did not survive a failed write", log.String())
	}
}

func TestListenersRecover(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	root := t.TempDir()
	write(t, filepath.Join(root, "index.html"), "working")
	listen := func() net.Listener { l, e := net.Listen("tcp", testnet.Address(t)); must(t, e); return l }
	held, free := listen(), listen()
	defer held.Close()
	addr := free.Addr().String()
	blocked := held.Addr().String()
	server := func(addr string) object {
		return object{"listen": []string{addr}, "automatic_https": object{"disable": true}, "routes": []object{rule("127.0.0.1", route{Root: root})}}
	}
	servers := object{"private8500": server(addr), "public": server(blocked)}
	cfg, e := json.Marshal(object{"storage": object{"module": "file_system", "root": t.TempDir()}, "admin": object{"disabled": true, "config": object{"persist": false}}, "apps": object{"http": object{"servers": servers}}})
	must(t, e)
	free.Close()
	var g gateway
	defer caddy.Stop()
	must(t, g.load(cfg))
	if len(g.failed) != 1 || g.failed["public"] == "" {
		t.Fatal(g.failed)
	}
	check := func(addr string) {
		res, e := probe.Get("http://" + addr)
		for end := time.Now().Add(5 * time.Second); e != nil && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			res, e = probe.Get("http://" + addr) // the old listener closes a moment after a change
		}
		must(t, e)
		defer res.Body.Close()
		b, e := io.ReadAll(res.Body)
		must(t, e)
		if string(b) != "working" {
			t.Fatal("site unavailable")
		}
	}
	check(addr)
	n := testnet.New(t, "one").Node["one"]
	m := manager{Daemon: node.NewDaemon(n)}
	must(t, node.WriteJSON(n.State("listeners.json"), map[string]string{"private8500": g.failed["public"]}))
	j := m.lock("demo")
	defer j.unlock()
	if j.listener(t.Context(), Site{Port: 8500}) == nil {
		t.Fatal("missing listener error")
	}
	held.Close()
	g.retry = time.Now().Add(time.Minute)
	must(t, g.load(cfg))
	if len(g.failed) != 1 {
		t.Fatal("retried too soon")
	}
	g.retry = time.Time{}
	must(t, g.load(cfg))
	if len(g.failed) != 0 {
		t.Fatal(g.failed)
	}
	check(addr)
	check(blocked)
}
func TestProxyAndFiles(t *testing.T) {
	n := testnet.New(t, "one").Node["one"]
	s := Site{Name: "demo", On: "one", Kind: "proxy", Port: 8500}
	for _, addr := range []string{"127.0.0.1:3773", "127.0.0.1:8443", "127.0.0.1:08940", "0.0.0.0:8940", "one.example.ts.net:8940", "[::1]:8941", "127.0.0.1:8942", "localhost:3773", "example.org:8080", "[::ffff:127.0.0.1]:8940"} {
		s.To = addr
		if validate(n.Settings(), s) == nil {
			t.Fatal(addr)
		}
	}
	s.To = "127.0.0.1:8080"
	must(t, validate(n.Settings(), s))
	dir := t.TempDir()
	outside := t.TempDir()
	write(t, filepath.Join(outside, "index.html"), "other")
	write(t, filepath.Join(dir, "files", "one.txt"), "ok")
	must(t, os.Symlink(outside, filepath.Join(dir, "outside")))
	for _, path := range []string{"/", "/files/", "/outside/", "/outside/index.html"} {
		w := httptest.NewRecorder()
		must(t, (route{Root: dir}).ServeHTTP(w, httptest.NewRequest("GET", path, nil), nil))
		if w.Code != 404 {
			t.Fatal(path)
		}
	}
	if help := portAdvice(":80"); !strings.Contains(help, "sudo sh") || !strings.Contains(help, "net.ipv4.ip_unprivileged_port_start=80") || !strings.Contains(help, "/etc/sysctl.d/") {
		t.Fatal(help)
	}
}
func TestLateBackupAndHealth(t *testing.T) {
	var st State
	at := time.Date(2026, 6, 4, 6, 0, 0, 0, time.UTC)
	b := &Backup{When: "0 2 * * *"}
	if st.due(b, "America/Los_Angeles", at) || !st.NextBackup.Equal(at.Add(3*time.Hour)) {
		t.Fatal("zone ignored")
	}
	buf, _ := json.Marshal(st)
	st = State{}
	must(t, json.Unmarshal(buf, &st))
	if !st.due(b, "America/Los_Angeles", at.Add(28*time.Hour)) || st.due(b, "America/Los_Angeles", at.Add(29*time.Hour)) {
		t.Fatal("late backup missed or repeated")
	}
	n := setup(t)
	j := n.hosts["one"].lock("demo")
	defer j.unlock()
	count := 0
	reportTrouble = func(context.Context, *node.Node, notify.Trouble) error { count++; return nil }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer srv.Close()
	if code, e := check(t.Context(), Site{Version: 1}, deployment{Version: 1, Target: srv.URL}); code != 503 || e == nil {
		t.Fatal("lost the answer of the app", code, e)
	}
	fail := errors.New("offline")
	for _, e := range []error{fail, fail, nil, fail, fail} {
		j.health(t.Context(), e)
	}
	if count != 0 {
		t.Fatal("early health warning")
	}
	j.health(t.Context(), fail)
	j.health(t.Context(), fail)
	if count != 1 {
		t.Fatal("missing or repeated warning")
	}
}
func TestComposeOptions(t *testing.T) {
	slow(t)
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("needs Compose")
	}
	n := testnet.New(t, "one").Node["one"]
	dir := t.TempDir()
	write(t, filepath.Join(dir, "compose.yml"), `
x-shared: &common
  image: test
  init: true
  cap_drop: [ALL]
  cap_add: [NET_BIND_SERVICE]
  stop_signal: SIGTERM
  labels: {project: app}
  tmpfs: [/cache]
services:
  db:
    <<: *common
    networks: [backend]
    volumes:
      - type: volume
        source: db
        target: /data
  web:
    profiles: [site]
    extends: db
    build:
      context: .
      target: final
      args: {NAME: example}
    configs: [app]
    secrets: [conf]
    extra_hosts: ["box=192.0.2.5"]
    hostname: example
    ports:
      - target: 80
        published: '8080'
    networks:
      frontend:
        aliases: [files]
  worker:
    env_file: .env
    stop_grace_period: 95s
    <<: *common
    profiles: [more]
networks:
  backend: {internal: true}
  frontend: {}
configs:
  app: {file: app.txt}
secrets:
  conf: {file: conf.txt}
`)
	s := WithSalt(Site{Name: "demo", On: n.Name, Kind: "stack", Compose: "compose.yml", Service: "web", Inner: 80})
	doc, e := manifest(t.Context(), n, &s, dir, "v1")
	must(t, e)
	services := doc["services"].(object)
	web := services["web-v1"].(object)
	db := services["db-v1"].(object)
	for _, a := range []object{web, services["worker-v1"].(object)} {
		b, err := json.Marshal(a)
		must(t, err)
		if !strings.Contains(string(b), appFile(n, s.Name)) || !strings.Contains(string(b), n.Me().Host) || strings.Contains(string(b), Key(n, s)) {
			t.Fatal("missing or exposed site environment")
		}
	}
	if db["env_file"] != nil {
		t.Fatal("gave an unrelated service the site key")
	}
	if db["stop_grace_period"] != "60s" || services["worker-v1"].(object)["stop_grace_period"] != "95s" {
		t.Fatalf("wrong stop grace periods %v %v", db["stop_grace_period"], services["worker-v1"].(object)["stop_grace_period"])
	}
	nets := doc["networks"].(object)
	if nets["backend-v1"].(object)["internal"] != true || nets["frontend-v1"].(object)["internal"] == true || len(db["networks"].(object)) != 1 || len(web["networks"].(object)) != 2 {
		t.Fatal("network memberships")
	}
	if web["networks"].(object)["frontend-v1"].(object)["aliases"].([]any)[0] != "files" || web["build"].(object)["target"] != "final" || web["build"].(object)["args"] == nil {
		t.Fatal("lost build options or aliases")
	}
	for _, field := range strings.Fields("init cap_drop cap_add labels stop_signal tmpfs hostname extra_hosts secrets configs") {
		if web[field] == nil {
			t.Fatal(field)
		}
	}
	if profiles := webProfiles(doc, "web-v1"); len(profiles) != 1 || profiles[0] != "site" {
		t.Fatal("web profile not enabled")
	}
	if services["worker-v1"].(object)["profiles"] == nil {
		t.Fatal("profiles dropped")
	}
	write(t, filepath.Join(dir, "compose.yml"), "services:\n  base:\n    image: app\n    ports: ['8080:80']\n  web:\n    extends: base\n")
	src, e := scan(t.Context(), dir, nil)
	must(t, e)
	s.Inner = 0
	_, e = detect(t.Context(), n, &s, src)
	must(t, e)
	if s.Inner != 80 {
		t.Fatal("inherited port missed")
	}
	if e := buildOptions(object{"unsafe_key": true}, dir); e == nil || !strings.Contains(e.Error(), "unsafe_key") {
		t.Fatal("lost build option")
	}
}
func TestLiveLogs(t *testing.T) {
	n := setup(t)
	j := n.hosts["one"].lock("demo")
	defer j.unlock()
	dir := t.TempDir()
	value := rand.Text()
	write(t, j.path("env"), "APP="+value)
	script := filepath.Join(dir, "docker")
	write(t, script, "#!/bin/sh\necho 'building' >&2\ncat \"$5\" >&2\necho 'build failed here' >&2\nexit 1\n")
	must(t, os.Chmod(script, 0700))
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	j.st.Steps = []Step{{Name: "Build", State: "running"}}
	seen := false
	ctx := context.WithValue(t.Context(), logKey{}, func(text string) {
		j.st.Steps[0].Text = text
		j.tell()
		ans, e := send(t.Context(), n.Node["one"], "one", request{Action: "logs", Name: "demo"}, nil)
		must(t, e)
		if strings.Contains(ans.Text, value) {
			t.Fatal("unmasked env")
		}
		if strings.Contains(ans.Text, "building") {
			seen = true
		}
	})
	_, err := compose(ctx, j.Node, j.name, deployment{}, "build")
	if !seen || err == nil || !strings.Contains(err.Error(), "build failed here") || strings.Contains(err.Error(), value) {
		t.Fatal("missing or unsafe logs")
	}
}
func TestIncremental(t *testing.T) {
	n := setup(t)
	j := n.hosts["two"].lock("demo")
	defer j.unlock()
	s := Site{Name: "demo", Kind: "static", Backup: &Backup{To: "one", Dir: t.TempDir()}}
	write(t, j.path("data", "file"), strings.Repeat("data", 1<<18))
	_, e := j.backup(t.Context(), s)
	must(t, e)
	root := filepath.Join(s.Backup.Dir, "lynk-sites", "demo")
	var snap snapshot
	must(t, read(filepath.Join(root, backups(root)[0], "manifest.json"), &snap))
	r, e := j.stream(t.Context(), s, snap, false)
	must(t, e)
	b, e := io.ReadAll(r)
	must(t, e)
	r.Close()
	if len(b) > 4096 {
		t.Fatal("unchanged file was sent")
	}
	write(t, j.path("data", "new"), "changed")
	r, e = j.stream(t.Context(), s, snap, false)
	must(t, e)
	b, e = io.ReadAll(r)
	must(t, e)
	r.Close()
	if len(b) > 8192 || !bytes.Contains(b, []byte("changed")) {
		t.Fatal("wrong delta")
	}
	if _, e = receiveSnapshot(bytes.NewReader(b[:len(b)-1]), t.TempDir(), filepath.Join(root, backups(root)[0]), snap, false, false); e == nil {
		t.Fatal("incomplete transfer committed")
	}
	if e = availableSpace(root, 1<<62); e == nil {
		t.Fatal("space not checked")
	}
}

func TestCleanupReported(t *testing.T) {
	nw := setup(t)
	m := nw.hosts["one"]
	s := Site{On: "one", Name: "demo", Version: 1, Kind: "container", Inner: 80, Service: "web", Port: 8500, Stopped: time.Now(), Until: time.Now().AddDate(0, 0, -15)}
	_, err := m.Save(t.Context(), "test", "expired", func(settings.Files) (map[string]string, error) {
		return map[string]string{"sites/demo.yaml": settings.Encode(s)}, nil
	})
	must(t, err)
	j := m.lock("demo")
	defer j.unlock()
	write(t, j.path("data", "row"), "kept")
	got := ""
	reportTrouble = func(_ context.Context, _ *node.Node, tr notify.Trouble) error { got = tr.Key; return nil }
	dir := t.TempDir()
	docker := filepath.Join(dir, "docker")
	write(t, docker, "#!/bin/sh\nexit 1\n")
	must(t, os.Chmod(docker, 0700))
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	j.inspect(t.Context(), s)
	if got != "site/demo/cleanup" || !exists(j.path("data", "row")) {
		t.Fatal("cleanup failure forgotten")
	}
}

func TestRouted(t *testing.T) {
	n := &node.Node{Home: t.TempDir()}
	j := &job{manager: &manager{Daemon: &node.Daemon{Node: n}}, name: "shop"}
	j.routed(t.Context(), "v2") // no gateway: no wait
	must(t, node.WriteJSON(n.State("routes.json"), map[string]string{"shop": "v1"}))
	done := make(chan bool)
	go func() { j.routed(t.Context(), "v2"); close(done) }()
	select {
	case <-done:
		t.Fatal("did not wait for the gateway")
	case <-time.After(150 * time.Millisecond):
	}
	must(t, node.WriteJSON(n.State("routes.json"), map[string]string{"shop": "v2"}))
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("did not see the switch")
	}
}
