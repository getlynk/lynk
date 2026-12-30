package site

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/service"
	"github.com/getlynk/lynk/internal/settings"
)

func TestGatewayUnavailablePage(t *testing.T) {
	t.Parallel()
	// Listen and immediately close so dialing gets connection refused.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	closedAddr := ln.Addr().String()
	ln.Close()

	t.Run("private html", func(t *testing.T) {
		h := route{Site: "demo-preview", Kind: "proxy", Target: "http://" + closedAddr}
		req := httptest.NewRequest("GET", "https://box.example.ts.net:8501/", nil)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
		w := httptest.NewRecorder()
		must(t, h.ServeHTTP(w, req, nil))
		if w.Code != http.StatusBadGateway {
			t.Fatalf("got status %d, want 502", w.Code)
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("got content-type %q", ct)
		}
		body := w.Body.String()
		for _, want := range []string{"demo-preview is not answering", "dev server", "lynk site show demo-preview", "lynk site logs demo-preview", "Try again"} {
			if !strings.Contains(body, want) {
				t.Errorf("missing %q in body:\n%s", want, body)
			}
		}
	})

	t.Run("private json", func(t *testing.T) {
		h := route{Site: "demo-preview", Kind: "proxy", Target: "http://" + closedAddr}
		req := httptest.NewRequest("GET", "https://box.example.ts.net:8501/api", nil)
		req.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		must(t, h.ServeHTTP(w, req, nil))
		if w.Code != http.StatusBadGateway {
			t.Fatalf("got status %d, want 502", w.Code)
		}
		var out map[string]string
		must(t, json.Unmarshal(w.Body.Bytes(), &out))
		if out["site"] != "demo-preview" || !strings.Contains(out["error"], "not answering") {
			t.Fatalf("unexpected json: %v", out)
		}
	})

	t.Run("public hides internal details", func(t *testing.T) {
		h := route{Site: "internal-name", Kind: "proxy", Forward: true, PublicName: "app.example.org", Target: "http://" + closedAddr}
		req := httptest.NewRequest("GET", "https://app.example.org/", nil)
		w := httptest.NewRecorder()
		must(t, h.ServeHTTP(w, req, nil))
		if w.Code != http.StatusBadGateway {
			t.Fatalf("got status %d, want 502", w.Code)
		}
		body := w.Body.String()
		if !strings.Contains(body, "app.example.org is not answering") {
			t.Fatalf("missing public heading:\n%s", body)
		}
		for _, secret := range []string{"internal-name", "lynk site", "127.0.0.1"} {
			if strings.Contains(body, secret) {
				t.Errorf("public page leaked %q:\n%s", secret, body)
			}
		}
	})

	t.Run("head has no body", func(t *testing.T) {
		h := route{Site: "demo", Kind: "proxy", Target: "http://" + closedAddr}
		req := httptest.NewRequest("HEAD", "https://box.example.ts.net:8501/", nil)
		w := httptest.NewRecorder()
		must(t, h.ServeHTTP(w, req, nil))
		if w.Code != http.StatusBadGateway || w.Body.Len() != 0 {
			t.Fatalf("status=%d len=%d", w.Code, w.Body.Len())
		}
	})

	t.Run("container 503 has readable page", func(t *testing.T) {
		h := route{Site: "shop", Kind: "container", ID: "missing-container", Home: t.TempDir(), Target: "http://" + closedAddr}
		req := httptest.NewRequest("GET", "https://box.example.ts.net:8501/", nil)
		w := httptest.NewRecorder()
		must(t, h.ServeHTTP(w, req, nil))
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "shop is unavailable") {
			t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
		}
	})
}

func TestPublishPortSessionAndLiveStatus(t *testing.T) {
	oldInspector := portInspector
	t.Cleanup(func() { portInspector = oldInspector })

	n := setup(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	_, portStr, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	must(t, err)

	// An ephemeral agent session scope is refused at publish time.
	portInspector = func(context.Context, int) (portOwner, bool) {
		return portOwner{PID: 42, Unit: "t3code-agent-abcd.scope", Ephemeral: true, Session: true}, true
	}
	out := n.call(false, "publish", "demo", portStr, "--json")
	if !strings.Contains(out, `"code": "site_ephemeral"`) || !strings.Contains(out, "lynk site publish demo "+portStr+" -- COMMAND") {
		t.Fatalf("expected site_ephemeral error, got:\n%s", out)
	}
	if len(All(n.Node["one"].Settings())) != 0 {
		t.Fatal("refused publish still wrote settings")
	}

	// An interactive non-agent session succeeds with a clear warning.
	portInspector = func(context.Context, int) (portOwner, bool) {
		return portOwner{PID: 42, Unit: "session-7.scope", Session: true}, true
	}
	out = n.call(true, "publish", "demo", portStr)
	if !strings.Contains(out, "not managed by LYNK") || !strings.Contains(out, "lynk site publish demo "+portStr+" -- COMMAND") {
		t.Fatalf("expected session warning, got:\n%s", out)
	}

	// While server is up, site show reports live.
	out = n.call(true, "show", "demo", "--json")
	var shown struct {
		Text  []string `json:"text"`
		State State    `json:"state"`
	}
	must(t, json.Unmarshal([]byte(out), &shown))
	if shown.State.State != "live" || len(shown.Text) == 0 || !strings.Contains(shown.Text[0], "live") {
		t.Fatalf("expected live status, got state=%q line=%v", shown.State.State, shown.Text)
	}

	// Stop the server and immediately check site show without waiting for background inspect.
	srv.Close()
	out = n.call(true, "show", "demo", "--json")
	shown = struct {
		Text  []string `json:"text"`
		State State    `json:"state"`
	}{}
	must(t, json.Unmarshal([]byte(out), &shown))
	if shown.State.State != "unhealthy" || !strings.Contains(shown.State.Text, "did not answer") {
		t.Fatalf("site show hid dead server: state=%q text=%q", shown.State.State, shown.State.Text)
	}
	if len(shown.Text) == 0 || !strings.Contains(shown.Text[0], "unhealthy") || strings.Contains(shown.Text[0], "  live") {
		t.Fatalf("site show headline lied: %q", shown.Text)
	}
	// Check that a cancelled show request does not mark a healthy site unhealthy.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv2.Close()
	_, port2Str, err := net.SplitHostPort(strings.TrimPrefix(srv2.URL, "http://"))
	must(t, err)
	portInspector = func(context.Context, int) (portOwner, bool) {
		return portOwner{PID: 55, Unit: "app.service"}, true
	}
	n.call(true, "publish", "demo2", port2Str)
	j2 := n.hosts["one"].lock("demo2")
	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	s2, err := Get(n.Node["one"].Settings(), "demo2")
	must(t, err)
	j2.probeLive(cancelCtx, s2)
	j2.unlock()
	if n.hosts["one"].told["demo2"].State != "live" {
		t.Fatalf("cancelled probeLive overwrote healthy state: %+v", n.hosts["one"].told["demo2"])
	}

	// Remote bare-port publish (--on two) still surfaces non-fatal session warning.
	portInspector = func(context.Context, int) (portOwner, bool) {
		return portOwner{PID: 56, Unit: "session-9.scope", Session: true}, true
	}
	remoteOut := n.call(true, "publish", "remote-warn", port2Str, "--on", "two")
	if !strings.Contains(remoteOut, "not managed by LYNK") {
		t.Fatalf("remote bare-port publish dropped session warning:\n%s", remoteOut)
	}
}

func TestManagedDevServerLifecycle(t *testing.T) {
	oldInstall, oldLook, oldRemove, oldRestart, oldLogs, oldInspector := install, lookUnit, removeUnit, restartUnit, unitLogs, portInspector
	t.Cleanup(func() {
		install, lookUnit, removeUnit, restartUnit, unitLogs, portInspector = oldInstall, oldLook, oldRemove, oldRestart, oldLogs, oldInspector
	})

	// Pick an unused port by binding and closing a listener.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	portStr := strconv.Itoa(port)
	ln.Close()

	// Also start an unrelated server on another port to verify port-change protection.
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer otherSrv.Close()
	_, otherPortStr, err := net.SplitHostPort(strings.TrimPrefix(otherSrv.URL, "http://"))
	must(t, err)
	otherPort, err := strconv.Atoi(otherPortStr)
	must(t, err)

	var mu sync.Mutex
	var installed service.Unit
	var runningSrv *http.Server
	var runningLn net.Listener
	unitExists := false
	unitFailed := false
	unitWhy := ""
	removedCount := 0
	restartedCount := 0
	statusCode := http.StatusOK
	hideInspector := false

	stopMock := func() {
		if runningSrv != nil {
			_ = runningSrv.Close()
			runningSrv = nil
		}
		if runningLn != nil {
			_ = runningLn.Close()
			runningLn = nil
		}
	}
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		stopMock()
	})

	install = func(_ context.Context, u service.Unit) error {
		mu.Lock()
		defer mu.Unlock()
		installed = u
		unitExists = true
		stopMock()
		cmd := u.Argv[len(u.Argv)-1]
		if strings.Contains(cmd, "fail-cmd") {
			unitFailed = true
			unitWhy = "exit-code"
			return nil
		}
		unitFailed = false
		unitWhy = ""
		code := statusCode
		if strings.Contains(cmd, "404-cmd") {
			code = http.StatusNotFound
		}
		l, e := net.Listen("tcp", local(port))
		if e != nil {
			return e
		}
		s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
		})}
		runningLn, runningSrv = l, s
		go s.Serve(l)
		return nil
	}
	lookUnit = func(_ context.Context, name string) (service.State, error) {
		mu.Lock()
		defer mu.Unlock()
		if !unitExists || installed.Name != name {
			return service.State{}, nil
		}
		return service.State{Exists: true, Running: !unitFailed && runningSrv != nil, Failed: unitFailed, Why: unitWhy}, nil
	}
	removeUnit = func(_ context.Context, name string) error {
		mu.Lock()
		defer mu.Unlock()
		if unitExists && installed.Name == name {
			unitExists = false
			removedCount++
			stopMock()
		}
		return nil
	}
	restartUnit = func(_ context.Context, name string) error {
		mu.Lock()
		defer mu.Unlock()
		if unitExists && installed.Name == name {
			restartedCount++
		}
		return nil
	}
	unitLogs = func(_ context.Context, _ string, _ int) (string, error) {
		return "dev server ready on " + portStr + "\nAPI_KEY=sk_live_1234567890abcdef\n", nil
	}
	portInspector = func(_ context.Context, p int) (portOwner, bool) {
		mu.Lock()
		defer mu.Unlock()
		if p == otherPort {
			return portOwner{PID: 777, Unit: "other-app.service"}, true
		}
		if hideInspector {
			return portOwner{PID: 99, Session: true}, true
		}
		if unitExists && !unitFailed && p == port {
			return portOwner{PID: 99, Unit: installed.Name + ".service"}, true
		}
		return portOwner{}, false
	}

	n := setup(t)
	appDir := t.TempDir()

	// Reject a command containing a secret.
	n.call(false, "publish", "demo", portStr, "--dir", appDir, "--", "API_TOKEN=sk_live_1234567890abcdef", "dev")

	// Reject -- COMMAND with a folder instead of a port.
	n.call(false, "publish", "demo", appDir, "--", "pnpm", "dev")

	// Dry run prints the plan without installing the unit or writing settings.
	dryOut := n.call(true, "publish", "demo", portStr, "--dir", appDir, "--dry-run", "--", "pnpm", "dev")
	if !strings.Contains(dryOut, "lynk-site-demo") || unitExists || len(All(n.Node["one"].Settings())) != 0 {
		t.Fatalf("dry run misbehaved: unitExists=%v out=\n%s", unitExists, dryOut)
	}

	// Real publish installs a grouped user service and brings the site live.
	pubOut := n.call(true, "publish", "demo", portStr, "--dir", appDir, "--", "pnpm", "dev")
	if !strings.Contains(pubOut, "live") || !unitExists || !installed.Group || installed.Name != "lynk-site-demo" || installed.Dir != appDir {
		t.Fatalf("publish failed: unit=%+v out=\n%s", installed, pubOut)
	}
	if !exists(n.Node["one"].Data("sites", "demo", "server.json")) {
		t.Fatal("missing server.json")
	}

	// Site logs returns redacted service logs.
	logsOut := n.call(true, "logs", "demo")
	if !strings.Contains(logsOut, "dev server ready") || strings.Contains(logsOut, "sk_live_1234567890abcdef") {
		t.Fatalf("unexpected logs output:\n%s", logsOut)
	}

	// Site show includes server.json with masked env names.
	showOut := n.call(true, "show", "demo")
	if !strings.Contains(showOut, "server.json") || !strings.Contains(showOut, "lynk-site-demo") {
		t.Fatalf("show missing server.json:\n%s", showOut)
	}

	// Republish with the same command restarts the service.
	n.call(true, "publish", "demo", portStr, "--dir", appDir, "--", "pnpm", "dev")
	if restartedCount != 1 {
		t.Fatalf("expected 1 restart on republish, got %d", restartedCount)
	}

	// Failed update rolls back to the previous working dev server.
	failOut := n.call(false, "publish", "demo", portStr, "--dir", appDir, "--", "fail-cmd")
	if !strings.Contains(failOut, "dev server failed") || !strings.Contains(failOut, "dev server ready") {
		t.Fatalf("expected fast failure with logs, got:\n%s", failOut)
	}
	if !unitExists || installed.Argv[len(installed.Argv)-1] != "pnpm dev" {
		t.Fatalf("did not restore previous dev server after failed update: %+v", installed)
	}

	// Changing to an occupied port owned by another app must be refused even while our unit is running.
	busyOut := n.call(false, "publish", "demo", otherPortStr, "--dir", appDir, "--", "pnpm", "dev")
	if !strings.Contains(busyOut, "already in use") {
		t.Fatalf("allowed moving managed site onto another app's port:\n%s", busyOut)
	}

	// Steady HTTP 404 fails fast with the --health hint and restores the previous server.
	notFoundOut := n.call(false, "publish", "demo", portStr, "--dir", appDir, "--", "404-cmd")
	if !strings.Contains(notFoundOut, "HTTP 404") || !strings.Contains(notFoundOut, "--health") {
		t.Fatalf("404 did not fail fast with --health hint:\n%s", notFoundOut)
	}
	if !unitExists || installed.Argv[len(installed.Argv)-1] != "pnpm dev" {
		t.Fatalf("did not restore previous dev server after 404 failure: %+v", installed)
	}

	// Bare-port republish on the same port while managed (even if inspector misses unit label) keeps the unit alive.
	mu.Lock()
	hideInspector = true
	mu.Unlock()
	n.call(true, "publish", "demo", portStr)
	mu.Lock()
	hideInspector = false
	mu.Unlock()
	if !unitExists || !exists(n.Node["one"].Data("sites", "demo", "server.json")) {
		t.Fatalf("bare-port republish killed running managed dev server: unitExists=%v", unitExists)
	}

	// Update to v2 command, then roll back to v1: rollback must restore v1's command.
	n.call(true, "publish", "demo", portStr, "--dir", appDir, "--", "pnpm", "dev-v2")
	if installed.Argv[len(installed.Argv)-1] != "pnpm dev-v2" {
		t.Fatalf("did not switch to v2 command: %+v", installed)
	}
	v1 := n.site().Version - 1
	n.call(true, "rollback", "demo", strconv.Itoa(v1))
	if installed.Argv[len(installed.Argv)-1] != "pnpm dev" {
		t.Fatalf("rollback did not restore v1 command: %+v", installed)
	}

	// Stop removes the unit while keeping server.json so start can restore it.
	n.call(true, "stop", "demo")
	if unitExists || !exists(n.Node["one"].Data("sites", "demo", "server.json")) {
		t.Fatalf("stop did not remove unit or lost server.json: unitExists=%v", unitExists)
	}

	// Failed publish while stopped must NOT resurrect the stopped service.
	n.call(false, "publish", "demo", portStr, "--dir", appDir, "--", "fail-cmd")
	if unitExists {
		t.Fatal("failed publish on a stopped site resurrected its service")
	}
	if !exists(n.Node["one"].Data("sites", "demo", "server.json")) {
		t.Fatal("failed publish on stopped site deleted saved server.json")
	}

	// Start restores the stopped dev server.
	n.call(true, "start", "demo")
	if !unitExists {
		t.Fatal("start did not reinstall dev server")
	}

	// Expiry stops and removes the dev server unit automatically.
	s := n.site()
	s.Until = time.Now().Add(-time.Hour)
	m := n.hosts["one"]
	_, err = m.Save(t.Context(), "test", "expire", func(settings.Files) (map[string]string, error) {
		return map[string]string{"sites/demo.yaml": settings.Encode(s)}, nil
	})
	must(t, err)
	j := m.lock("demo")
	j.inspect(t.Context(), s)
	j.unlock()
	if unitExists || m.told["demo"].State != "stopped" {
		t.Fatalf("expiry did not stop managed dev server: unitExists=%v state=%q", unitExists, m.told["demo"].State)
	}

	// Start again, switch to static site, then roll back to the dev server version.
	n.call(true, "start", "demo")
	if !unitExists {
		t.Fatal("start after expiry failed")
	}
	managedVer := n.site().Version
	staticDir := t.TempDir()
	write(t, filepath.Join(staticDir, "index.html"), "static")
	n.call(true, "publish", "demo", staticDir)
	if unitExists || exists(n.Node["one"].Data("sites", "demo", "server.json")) {
		t.Fatalf("switching to static site left dev server behind: unitExists=%v", unitExists)
	}
	n.call(true, "rollback", "demo", strconv.Itoa(managedVer))
	if !unitExists || !exists(n.Node["one"].Data("sites", "demo", "server.json")) {
		t.Fatalf("rolling back from static to managed dev server did not restore unit: unitExists=%v", unitExists)
	}

	// Remote publish (--on two) + source-less republish resolves server.json on two.
	n.call(true, "rm", "demo")
	n.call(true, "publish", "demo", portStr, "--on", "two", "--dir", appDir, "--", "pnpm", "dev")
	if n.site().On != "two" || n.site().SourceMachine != "two" || !exists(n.Node["two"].Data("sites", "demo", "server.json")) {
		t.Fatalf("remote managed publish recorded wrong source machine: %+v", n.site())
	}
	n.call(true, "publish", "demo")
	if !unitExists || n.site().On != "two" {
		t.Fatalf("source-less remote republish failed: unitExists=%v site=%+v", unitExists, n.site())
	}
	n.call(true, "rm", "demo")
	if unitExists || exists(n.Node["two"].Data("sites", "demo", "server.json")) || removedCount < 3 {
		t.Fatalf("rm did not clean up dev server: unitExists=%v removedCount=%d", unitExists, removedCount)
	}
	_ = os.RemoveAll(appDir)
}
