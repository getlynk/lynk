package machine

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"filippo.io/age"
	"fmt"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func fake(t *testing.T, name, body string) {
	t.Helper()
	dir := t.TempDir()
	if e := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}
func TestJoin(t *testing.T) {
	w := testnet.New(t, "one")
	d := w.Start("one", nil)
	fake(t, "tailscale", `echo '{"Node":{"StableID":"device","Name":"two.example.ts.net.","Addresses":["100.80.1.2/32"]}}'`)
	h := JoinHandler(d)
	send := func(name, id, ip string) int {
		b, _ := json.Marshal(settings.Machine{Name: name, TailID: id, Address: "bad"})
		req := httptest.NewRequest("POST", "/api/join", bytes.NewReader(b))
		req.RemoteAddr = ip
		req.Header.Set("X-Lynk", "1")
		if name == "foreign" {
			req.Header.Set("X-Lynk-Network", networkID("another"))
		}
		out := httptest.NewRecorder()
		h.ServeHTTP(out, req)
		if out.Code == 200 {
			var a invitation
			if json.Unmarshal(out.Body.Bytes(), &a) != nil || a.Identity.Key != d.Key || a.Identity.Name != name {
				t.Fatal("wrong identity")
			}
			m, _ := a.Settings.Machine(name)
			if m.Address != "100.80.1.2" {
				t.Fatal("wrong address")
			}
		} else if strings.Contains(out.Body.String(), d.Key) {
			t.Fatal("identity leaked")
		}
		return out.Code
	}
	if send("foreign", "device", "100.80.1.2") != 412 {
		t.Fatal("allowed foreign network")
	}
	if _, err := d.Find("foreign"); err == nil {
		t.Fatal("recorded refused join")
	}
	if send("one", "device", "100.80.1.2") != 409 || send("two", "wrong", "100.80.1.2") != 403 || send("two", "device", "127.0.0.1") != 403 {
		t.Fatal("accepted a bad join")
	}
	for range 2 {
		if code := send("two", "device", "100.80.1.2"); code != 200 {
			t.Fatal(code)
		}
	}
}
func command(t *testing.T, n *node.Node, input string, args ...string) (int, string) {
	t.Helper()
	t.Setenv("LYNK_HOME", n.Home)
	var out bytes.Buffer
	code := cli.Commands(Commands()).Main(t.Context(), args, strings.NewReader(input), &out, &out)
	return code, out.String()
}
func TestNetworkSettings(t *testing.T) {
	w := testnet.New(t, "one", "two")
	d := w.Start("one", nil)
	run := func(in string, args ...string) string {
		code, out := command(t, d.Node, in, args...)
		if code != 0 {
			t.Fatal(out)
		}
		return out
	}
	run("", "machine", "set", "two", "--group", "sites=allow", "--always-on", "no", "--check", "copy=12", "--watch", "reports=report-*", "--label", "build=compiler")
	m, _ := d.Find("two")
	if m.AlwaysOn || m.Groups["sites"] != "allow" || m.Checks["copy"] != 12 || len(m.Watch) != 1 || len(m.Labels) != 1 {
		t.Fatal(m)
	}
	if code, _ := command(t, d.Node, "", "machine", "set", "two", "--group", "madeup=allow"); code == 0 {
		t.Fatal("unknown group")
	}
	run("first\n", "admin", "settings", "agents/AGENTS.md", "--write")
	run("second\n", "admin", "settings", "agents/AGENTS.md", "--write")
	rev := d.Settings().Rev
	if !strings.Contains(run("", "admin", "history"), rev[:12]) {
		t.Fatal("missing revision")
	}
	run("", "admin", "undo", rev)
	if d.Settings().Data["agents/AGENTS.md"] != "first\n" {
		t.Fatal("lost newline")
	}
	run("", "admin", "settings", "agents/AGENTS.md", "--rm")
	if _, ok := d.Settings().Data["agents/AGENTS.md"]; ok {
		t.Fatal("the file is still there")
	}
	run("", "admin", "undo", d.Settings().Rev)
	if code, _ := command(t, d.Node, "", "admin", "settings", "network.yaml", "--rm"); code == 0 || d.Settings().Data["agents/AGENTS.md"] != "first\n" {
		t.Fatal("network.yaml is gone or the removal can't be undone")
	}
	run("local only", "admin", "settings", "agents/one.md", "--write")
	own := filepath.Join(d.Home, ".codex/AGENTS.md")
	if e := node.WriteFile(own, []byte("personal")); e != nil {
		t.Fatal(e)
	}
	if e := agents(t.Context(), d.Node, false, false); e == nil {
		t.Fatal("did not report collision")
	}
	if b, _ := os.ReadFile(own); string(b) != "personal" {
		t.Fatal("overwrote instructions")
	}
	if e := agents(t.Context(), d.Node, false, true); e != nil {
		t.Fatal(e)
	}
	if b, _ := os.ReadFile(own); !strings.Contains(string(b), "local only") {
		t.Fatal("missing local rules")
	}
	if e := agents(t.Context(), d.Node, true, false); e != nil {
		t.Fatal(e)
	}
}
func TestPlacement(t *testing.T) {
	t.Parallel()
	m := settings.Machine{Name: "a", AlwaysOn: true}
	p := settings.Machine{Name: "b", Groups: map[string]string{"sites": "prefer"}}
	f := Facts{MemFree: 8e9, DiskFree: 100e9, Cores: 8, Tools: map[string]Tool{"docker": {OK: true}}}
	if networkReady([]settings.Machine{m}) != nil || networkReady([]settings.Machine{p, p}) == nil {
		t.Fatal("network requirements")
	}
	if g := groups(p, f); len(g) != len(settings.Groups) || g["crons"].Use || !g["sites"].Use || g["ios"].Can {
		t.Fatal(g)
	}
	look := func(v Facts) node.Look {
		b, _ := json.Marshal(v)
		return node.Look{Parts: map[string]json.RawMessage{"machine": b}}
	}
	looks := map[string]node.Look{"a": look(f), "b": look(f)}
	ms := []settings.Machine{m, p}
	need := Need{Group: "sites", Memory: 1e9}
	if c, e := Choose(ms, looks, need); e != nil || c.Machine != "b" {
		t.Fatal(c, e)
	}
	f.MemFree = 2e9
	looks["b"] = look(f)
	if c, e := Choose(ms, looks, need); e != nil || c.Machine != "a" {
		t.Fatal(c, e)
	}
	need.Only = "b"
	looks["b"] = node.Look{Away: true}
	if _, e := Choose(ms, looks, need); e == nil {
		t.Fatal("placed on sleeping machine")
	}
}
func TestFirstMachine(t *testing.T) {
	if testing.Short() {
		t.Skip("runs before a release")
	}
	wait, poll, cert := repairWait, versionPoll, certificateWait
	defer func() { repairWait, versionPoll, certificateWait = wait, poll, cert }()
	repairWait, versionPoll, certificateWait = 20*time.Millisecond, time.Millisecond, 20*time.Millisecond
	home := t.TempDir()
	t.Setenv("HOME", home)
	fake(t, "tailscale", `case "$1" in status) echo '{"BackendState":"Running","CertDomains":["host.example.ts.net"],"Self":{"DNSName":"host.example.ts.net.","ID":"device","TailscaleIPs":["100.64.2.1"]}}';; esac`)
	for _, k := range []string{"curl", "sudo", "systemctl", "loginctl", "launchctl", "gh", "t3", "docker", "claude", "codex", "gemini", "adb", "pnpm", "uv", "bun", "systemd-analyze"} {
		fake(t, k, "exit 0")
	}
	n := &node.Node{Home: home}
	for i := range 2 {
		code, out := command(t, n, "", "machine", "setup", "--yes", "--json", "--always-on")
		if code != 3 || !json.Valid([]byte(out)) {
			t.Fatal(code)
		}
		next, e := node.OpenAt(home)
		if e != nil || !next.IsHub() || !next.Me().AlwaysOn {
			t.Fatal("setup failed")
		}
		if _, e = age.ParseX25519Identity(next.Vault); e != nil || strings.Contains(out, next.Key) || strings.Contains(out, next.Vault) {
			t.Fatal("identity not private")
		}
		if i > 0 && n.Identity != next.Identity {
			t.Fatal("setup regenerated identity")
		}
		n = next
	}
}
func TestSignedUpdate(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	key, ver, url := node.PublicKey, node.Version, releases
	defer func() { node.PublicKey, node.Version, releases = key, ver, url }()
	node.PublicKey = base64.StdEncoding.EncodeToString(pub)
	node.Version = "v1.9.0"
	name := "lynk-" + runtime.GOOS + "-" + runtime.GOARCH
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	io.WriteString(w, "next")
	w.Close()
	list := fmt.Sprintf("lynk v1.10.0\n%x  %s\n%x  %s.gz\n", sha256.Sum256([]byte("next")), name, sha256.Sum256(z.Bytes()), name)
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(list)))
	mux := http.NewServeMux()
	mux.HandleFunc("/latest/download/checksums.txt", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, list) })
	mux.HandleFunc("/latest/download/checksums.txt.sig", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, sig) })
	mux.HandleFunc("/download/v1.10.0/"+name+".gz", func(w http.ResponseWriter, r *http.Request) { w.Write(z.Bytes()) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	releases = srv.URL
	v, b, e := release(t.Context(), false)
	if e != nil || v != "v1.10.0" || string(b) != "next" {
		t.Fatal(v, e)
	}
	node.Version = "v2.0.0"
	if _, _, e = release(t.Context(), false); e == nil {
		t.Fatal("accepted downgrade")
	}
	node.Version = "v1.9.0"
	node.PublicKey = base64.StdEncoding.EncodeToString(make([]byte, 32))
	if _, _, e = release(t.Context(), false); e == nil {
		t.Fatal("accepted bad signature")
	}
	path := filepath.Join(t.TempDir(), "program")
	os.WriteFile(path, []byte("before"), 0700)
	os.WriteFile(path+".previous", []byte("oldest"), 0700)
	if e = swap(path, b, func() error { return errors.New("unhealthy") }); e == nil {
		t.Fatal("no rollback")
	}
	if data, _ := os.ReadFile(path); string(data) != "before" {
		t.Fatal("failed rollback")
	}
	if data, _ := os.ReadFile(path + ".previous"); string(data) != "oldest" {
		t.Fatal("a failed update replaced the program to go back to")
	}
	if e = swap(path, b, func() error { return nil }); e != nil {
		t.Fatal(e)
	}
	if data, _ := os.ReadFile(path + ".previous"); string(data) != "before" {
		t.Fatal("missing fallback")
	}
}

// Set the shared program before parallel tests resume so Net.Start never needs t.Setenv.
func parallelNetwork(t *testing.T) {
	t.Helper()
	if err := os.Setenv("LYNK_PROGRAM", testnet.Program(t)); err != nil {
		t.Fatal(err)
	}
	t.Parallel()
}

func TestHubChange(t *testing.T) {
	parallelNetwork(t)
	w := testnet.New(t, "one", "two", "three")
	restart := make(chan string, 3)
	hook := func(d *node.Daemon) { hubHandlers(d, func() { restart <- d.Name }) }
	one := w.Start("one", hook)
	two := w.Start("two", hook)
	three := w.Start("three", nil)
	dir := t.TempDir()
	if e := exec.Command("git", "clone", "--quiet", one.Data("settings"), dir+"/settings").Run(); e != nil {
		t.Fatal(e)
	}
	repo := settings.Repo{Dir: dir + "/settings"}
	net := one.Settings().Network()
	net.Hub = "two"
	net.Term++
	f, e := repo.Save(t.Context(), settings.Change{Base: one.Settings().Rev, By: "two", Why: "Move hub", Files: map[string]string{"network.yaml": settings.Encode(net)}})
	if e != nil {
		t.Fatal(e)
	}
	if e = two.Promote(f, dir); e != nil {
		t.Fatal(e)
	}
	if <-restart != "two" {
		t.Fatal("new hub not staged")
	}
	w.Stop("two")
	two = w.Start("two", hook)
	if !two.IsHub() {
		t.Fatal("wrong hub")
	}
	select {
	case name := <-restart:
		if name != "one" {
			t.Fatal(name)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("old hub not restarted")
	}
	w.Stop("one")
	one = w.Start("one", hook)
	w.Wait("other peer follows new hub", func() bool { return three.Settings().Rev == f.Rev })
	if one.IsHub() || one.Hub != two.Me().Address {
		t.Fatal("old hub did not move")
	}
	if _, e := three.Save(t.Context(), "three", "after transfer", func(settings.Files) (map[string]string, error) {
		return map[string]string{"agents/AGENTS.md": "hello"}, nil
	}); e != nil {
		t.Fatal(e)
	}
	w.Wait("old hub gets the next change", func() bool { return one.Settings().Data["agents/AGENTS.md"] == "hello" })
}

func TestSameTermStopsBothHubs(t *testing.T) {
	parallelNetwork(t)
	w := testnet.New(t, "first", "second")
	a := w.Start("first", nil)
	b := w.Node["second"]
	if e := exec.Command("git", "clone", "--quiet", a.Data("settings"), b.Data("settings")).Run(); e != nil {
		t.Fatal(e)
	}
	repo := settings.Repo{Dir: b.Data("settings")}
	net := b.Settings().Network()
	net.Hub = "second"
	f, e := repo.Save(t.Context(), settings.Change{Base: b.Settings().Rev, By: "second", Why: "conflict fixture", Files: map[string]string{"network.yaml": settings.Encode(net)}})
	if e != nil {
		t.Fatal(e)
	}
	if e = node.WriteJSON(b.Data("settings.json"), f); e != nil {
		t.Fatal(e)
	}
	other := w.Start("second", nil)
	for _, d := range []*node.Daemon{a, other} {
		w.Wait("conflict stops writes", func() bool {
			end, e := d.BeginWrite()
			if e == nil {
				end()
			}
			return errors.Is(e, node.ErrPaused)
		})
		if _, e := os.Stat(d.Data("hub-conflict")); e != nil {
			t.Fatal(e)
		}
	}
}

func TestRetirementOutlivesAnnouncement(t *testing.T) {
	t.Parallel()
	w := testnet.New(t, "one", "two")
	d := node.NewDaemon(w.Node["one"])
	next := d.Settings()
	next.Data = maps.Clone(next.Data)
	net := next.Network()
	net.Hub = "two"
	net.Term++
	next.Data["network.yaml"] = settings.Encode(net)
	end, e := d.BeginWrite()
	if e != nil {
		t.Fatal(e)
	}
	defer end()
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() { result <- d.Follow(ctx, next, true) }()
	w.Wait("retirement recorded", func() bool { _, e := os.Stat(d.Data("switch.json")); return e == nil })
	cancel()
	if _, e := d.BeginWrite(); !errors.Is(e, node.ErrPaused) {
		t.Fatal("resumed during retirement")
	}
	if e := d.ResumeWrites(); e == nil {
		t.Fatal("released retirement")
	}
	end()
	if e := <-result; e != nil {
		t.Fatal(e)
	}
	n, e := node.OpenAt(d.Home)
	if e != nil {
		t.Fatal(e)
	}
	if node.NewDaemon(n).IsHub() {
		t.Fatal("retired hub reopened")
	}
}

// After the hub restarts, the target connects again only after a moment and still has older settings.
func TestHubWaitsForSettings(t *testing.T) {
	before, retry, poll := Handover, node.Retry, handoverPoll
	t.Cleanup(func() { Handover, node.Retry, handoverPoll = before, retry, poll })
	node.Retry, handoverPoll = 100*time.Millisecond, 5*time.Millisecond
	w := testnet.New(t, "one", "two")
	w.Start("one", nil)
	w.Stop("one")
	w.Start("two", nil)
	time.Sleep(15 * time.Millisecond) // it asked for the settings and waits to ask again
	one := w.Start("one", nil)
	moved := false
	Handover = func(_ context.Context, n *node.Node, name string) error {
		moved = w.Node[name].Settings().Rev == n.Settings().Rev
		return nil
	}
	if code, out := command(t, one.Node, "", "machine", "set", "two", "--about", "new"); code != 0 {
		t.Fatal(out)
	}
	if code, out := command(t, one.Node, "", "admin", "hub", "two"); code != 0 || !moved {
		t.Fatal(out)
	}
}

func TestHubWithoutStore(t *testing.T) {
	parallelNetwork(t)
	w := testnet.New(t, "hub", "peer")
	w.Start("hub", func(*node.Daemon) {})
	if storeOpens(t.Context(), w.Node["hub"]) == nil {
		t.Fatal("took a hub without its store for a healthy one")
	}
	if err := storeOpens(t.Context(), w.Node["peer"]); err != nil {
		t.Fatal(err)
	}
	w.Stop("hub")
	w.Start("hub", func(d *node.Daemon) {
		d.Mux.HandleFunc("/artifact/", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "who are you", 401) })
	})
	if err := storeOpens(t.Context(), w.Node["hub"]); err != nil {
		t.Fatal(err)
	}
}

// A busy machine that does not answer in time still has its tools, and one that never answered is not told to install them.
func TestSilentTools(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for _, name := range []string{"go", "node", "xcodebuild", "xcrun"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	last := map[string]Tool{"go": {OK: true, Version: "1.27"}, "bun": {OK: true, Version: "1"}, "xcode": {OK: true, Version: "27"}, "simulators": {OK: true, Version: "27.3"}}
	got, sure := tools(ctx, &node.Node{Home: dir}, last)
	if sure || got["go"] != last["go"] || got["bun"].OK || !strings.Contains(got["bun"].Why, "Install") || got["node"].OK || strings.Contains(got["node"].Why, "Install") {
		t.Fatal(sure, got)
	}
	if runtime.GOOS == "darwin" {
		first, _ := tools(ctx, &node.Node{Home: dir}, nil) // after a restart
		if got["simulators"] != last["simulators"] || strings.Contains(first["simulators"].Why, "Install") {
			t.Fatal(got["simulators"], first["simulators"])
		}
	}
}
