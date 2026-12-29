package machine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

func TestImageScope(t *testing.T) {
	cut := time.Now()
	i := imageInfo{RepoTags: []string{"example:tag"}, Created: cut.Add(-time.Hour)}
	if i.eligible(false, cut) || !i.eligible(true, cut) {
		t.Fatal("non-LYNK image")
	}
	i.Config.Labels = map[string]string{"com.docker.compose.project": "lynk-demo"}
	if !i.eligible(false, cut) {
		t.Fatal("owned image")
	}
	i.RepoTags = append(i.RepoTags, "ghcr.io/getlynk/lynk-convert:"+node.Version)
	if i.eligible(true, cut) {
		t.Fatal("converter")
	}
	i.RepoTags = nil
	i.Config.Labels = nil
	if !i.eligible(false, cut) {
		t.Fatal("dangling")
	}
}

func TestInterruptedUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lynk")
	if e := os.WriteFile(path, []byte("original"), 0700); e != nil {
		t.Fatal(e)
	}
	before, _ := os.Stat(path)
	var trial os.FileInfo
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("did not simulate interruption")
			}
		}()
		if e := swap(path, []byte("trial"), func() error {
			b, _ := os.ReadFile(path + ".previous")
			if string(b) != "original" {
				t.Fatal("backup missing during test")
			}
			if restored, e := RecoverUpdate(path); e != nil || restored {
				t.Fatal("rolled back live worker", e)
			}
			if e := swap(path, []byte("other"), func() error { return nil }); e == nil {
				t.Fatal("overlapping update")
			}
			trial, _ = os.Stat(path)
			if replaced(path, before) {
				t.Fatal("disturbed a live update")
			}
			panic("interrupted")
		}); e != nil {
			t.Fatal(e)
		}
	}()
	if !replaced(path, trial) || replaced(path, before) {
		t.Fatal("the services would go on with the wrong program")
	}
	b, _ := os.ReadFile(path)
	if string(b) != "original" {
		t.Fatal("wrong program")
	}
	if restored, e := RecoverUpdate(path); restored || e != nil {
		t.Fatal("repeated recovery", e)
	}
}

func TestReconcileAndHubReporter(t *testing.T) {
	w := testnet.New(t, "hub", "a", "b")
	d := w.Start("hub", nil)
	a := w.Start("a", nil)
	b := w.Start("b", nil)
	if !firstOnline(t.Context(), a.Node) || firstOnline(t.Context(), b.Node) {
		t.Fatal("expected first machine")
	}
	w.Stop("a")
	if !firstOnline(t.Context(), b.Node) {
		t.Fatal("expected failover")
	}
	if code, _ := command(t, d.Node, "", "machine", "doctor", "a"); code != 3 {
		t.Fatal("explicit check", code)
	}
	m := d.Me()
	m.TailID = "device"
	if _, e := d.Save(t.Context(), "hub", "test", func(settings.Files) (map[string]string, error) {
		return map[string]string{"machines/hub.yaml": settings.Encode(m)}, nil
	}); e != nil {
		t.Fatal(e)
	}
	var s tailStatus
	s.BackendState = "Running"
	s.Self.ID = "device"
	s.Self.DNSName = "changed.example.ts.net."
	s.Self.TailscaleIPs = []string{m.Address}
	if e := reconcile(t.Context(), d.Node, s, "environment"); e != nil {
		t.Fatal(e)
	}
	if d.Me().Host != "changed.example.ts.net" || d.Me().T3 != "environment" {
		t.Fatal("settings not refreshed")
	}
	var l checklist
	checkVersions(t.Context(), d.Node, &l, false)
	if len(l) != 1 || l[0].Done {
		t.Fatal("missing gateway version not detected")
	}
	if e := node.WriteFile(d.State("gateway-version"), []byte(node.Version)); e != nil {
		t.Fatal(e)
	}
	l = nil
	checkVersions(t.Context(), d.Node, &l, false)
	if !l.done("running version") {
		t.Fatal("wrong version")
	}
}
func TestArchiveAndUninstall(t *testing.T) {
	w := testnet.New(t, "one", "two")
	n := w.Node["one"]
	t.Setenv("HOME", n.Home)
	if _, e := archiveNetwork(t.Context(), n); e == nil {
		t.Fatal("archived active hub")
	}
	if code, _ := command(t, n, "", "admin", "uninstall"); code == 0 {
		t.Fatal("removed active hub")
	}
	if code, _ := command(t, n, "", "machine", "join", "different", "--replace"); code == 0 {
		t.Fatal("replaced active hub")
	}
	for _, name := range []string{"systemctl", "launchctl"} {
		fake(t, name, "exit 0")
	}
	n = w.Node["two"]
	t.Setenv("HOME", n.Home)
	if e := node.WriteFile(n.Data("before-agents", "old", "AGENTS.md"), []byte("personal")); e != nil {
		t.Fatal(e)
	}
	if e := restoreAgents(n); e != nil {
		t.Fatal(e)
	}
	if b, _ := os.ReadFile(filepath.Join(n.Home, ".codex/AGENTS.md")); string(b) != "personal" {
		t.Fatal("lost personal rules")
	}
	dir, e := archiveNetwork(t.Context(), n)
	if e != nil || !strings.HasPrefix(filepath.Base(dir), "old-hub-") {
		t.Fatal(e)
	}
	for _, p := range []string{"config/node.json", "data/settings.json"} {
		if _, e := os.Stat(filepath.Join(dir, p)); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = node.OpenAt(n.Home); e != node.ErrNotSetUp {
		t.Fatal("old identity active")
	}
}

func TestLoginAndGitChecks(t *testing.T) {
	t.Setenv("USER", "test")
	fake(t, "defaults", "echo other")
	fake(t, "git", "exit 1")
	if macLogin(t.Context()).check() || gitAvailable(t.Context()) {
		t.Fatal("accepted another login or a placeholder Git")
	}
	fake(t, "defaults", "echo test")
	fake(t, "fdesetup", "echo 'FileVault is On.'")
	if macLogin(t.Context()).check() {
		t.Fatal("accepted automatic login with FileVault on")
	}
	fake(t, "fdesetup", "echo 'FileVault is Off.'")
	fake(t, "git", `[ "$1" = --version ] && echo "git version 2"`)
	if !macLogin(t.Context()).check() || !gitAvailable(t.Context()) {
		t.Fatal("missed login or Git")
	}
}

func TestUninstallAfterUpdate(t *testing.T) {
	n := testnet.New(t, "one").Node["one"]
	p := filepath.Join(n.Home, ".local/bin/lynk")
	t.Setenv("HOME", n.Home)
	t.Setenv("LYNK_PROGRAM", p)
	for _, suffix := range []string{"", ".previous", ".pending"} {
		if e := node.WriteFile(p+suffix, []byte("trial")); e != nil {
			t.Fatal(e)
		}
	}
	run := func() int { code, _ := command(t, n, "", "admin", "uninstall"); return code }
	if run() == 0 {
		t.Fatal("uninstalled while pending")
	}
	if err := os.Remove(p + ".pending"); err != nil {
		t.Fatal(err)
	}
	lock, e := lockProgram(p)
	if e != nil {
		t.Fatal(e)
	}
	if run() == 0 {
		t.Error("uninstalled during swap")
	}
	lock.Close()
	if run() != 0 {
		t.Fatal("uninstall failed")
	}
	for _, file := range []string{p, p + ".previous"} {
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatal("left installed program")
		}
	}
	if _, err := os.Stat(n.Config("node.json")); err != nil {
		t.Fatal(err)
	}
}
