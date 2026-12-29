package hook

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

const allowedFunnel = `{"Self":{"ID":"test","CapMap":{"https":null,"funnel":[],"https://tailscale.com/cap/funnel-ports?ports=443,8443,10000":[]}}}`

func fakeTailscale(t *testing.T) string {
	// Several test binaries can run on one machine. Only one may use
	// the real loopback origin. Never displace anything already there.
	lock, err := os.OpenFile(filepath.Join(os.TempDir(), "lynk-test-"+strconv.Itoa(os.Getuid())+"-funnel.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lock.Close() })
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Skip("another test is using the Funnel port")
	}
	l, err := net.Listen("tcp", funnelAddr)
	if err != nil {
		t.Skip("port 8944 already occupied")
	}
	l.Close()
	dir := t.TempDir()
	script := `#!/bin/sh
case "$*" in
 'status --json') exec cat "$FAKE_TS/status";;
 'serve status --json') exec cat "$FAKE_TS/serve";;
 *)
   printf '%s\n' "$*" >"$FAKE_TS/call"
   echo $$ >"$FAKE_TS/pid"
   exec cat "$FAKE_TS/wait"
   ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "tailscale"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "wait"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("FAKE_TS", dir)
	if path, err := exec.LookPath("tailscale"); err != nil || path != filepath.Join(dir, "tailscale") {
		t.Fatal("missing Tailscale stand-in")
	}
	return dir
}

func TestPrepareFunnel(t *testing.T) {
	dir := fakeTailscale(t)
	w := testnet.New(t, "hub", "other")
	hub := w.Start("hub", startReceiver)
	n := w.Node["other"]
	f := n.Settings()
	write := func(file, s string) {
		t.Helper()
		if err := node.WriteFile(filepath.Join(dir, file), []byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	for _, missing := range []string{`"https":null,`, `"funnel":[],`, `443,8443,10000`} {
		write("status", strings.Replace(allowedFunnel, missing, "", 1))
		var out bytes.Buffer
		c := &cli.Ctx{Context: t.Context(), Out: &out}
		_, err := prepareFunnel(c, n, f)
		if !errors.Is(err, cli.Exit(3)) || !strings.Contains(out.String(), "https://login.tailscale.com/f/funnel?node=test") || !strings.Contains(out.String(), "approve it") {
			t.Fatal("missing approval", err)
		}
	}
	write("status", allowedFunnel)
	write("serve", `{"TCP":{"443":{}},"Foreground":{"other":{"TCP":{"10000":{}}}}}`)
	if _, err := prepareFunnel(t.Context(), n, f); err == nil || !strings.Contains(err.Error(), "443") || !strings.Contains(err.Error(), "10000") {
		t.Fatal("conflicts not named", err)
	}
	write("serve", `{"Foreground":{"other":{"TCP":{"443":{"HTTPS":true}}}}}`)
	if _, err := os.Stat(filepath.Join(dir, "call")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a probe started Funnel")
	}
	if answers(t.Context(), hub.Me().Address, 10000) {
		t.Skip("port 10000 already occupied")
	}
	at, err := prepareFunnel(t.Context(), n, f)
	if err != nil || at.On != "hub" || at.Port != 10000 {
		t.Fatal("did not avoid foreground Serve listener", at, err)
	}
	write("serve", "{}")
	if !answers(t.Context(), hub.Me().Address, 443) {
		at, err = prepareFunnel(t.Context(), n, f)
		if err != nil || at.Port != 443 {
			t.Fatal("did not prefer 443", at, err)
		}
	}
	if l, err := net.Listen("tcp", "127.0.0.1:8446"); err == nil {
		defer l.Close()
		if err := checkListeners(t.Context(), n, f, settings.Hook{On: "hub"}); err == nil || !strings.Contains(err.Error(), "8446") {
			t.Fatal("missed busy private port", err)
		}
	}
}

func TestFunnelSession(t *testing.T) {
	dir := fakeTailscale(t)
	w := testnet.New(t, "hub", "edge")
	n := w.Node["edge"]
	t.Setenv("LYNK_PROGRAM", testnet.Program(t))
	t.Setenv("LYNK_HOME", n.Home)
	t.Setenv("HOME", n.Home)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	f := n.Settings()
	g := f.Network()
	g.Funnel = &settings.Funnel{On: "edge", Port: 10000}
	f.Data["network.yaml"] = settings.Encode(g)
	f.Data["hooks/test.yaml"] = settings.Encode(settings.Hook{ID: "test", On: "hub", Via: Funnel, Verify: "url"})
	if err := node.WriteJSON(n.Data("settings.json"), f); err != nil {
		t.Fatal(err)
	}
	write := func(file, s string) {
		t.Helper()
		if err := node.WriteFile(filepath.Join(dir, file), []byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	write("status", allowedFunnel)
	write("serve", "{}")
	refused := func(why string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		var msg string
		KeepFunnel(ctx, n.Home, func(s string) {
			if s != "" {
				msg = s
				cancel()
			}
		})
		if !strings.Contains(msg, why) {
			t.Fatalf("wanted %s, got %s", why, msg)
		}
		if _, err := os.Stat(filepath.Join(dir, "call")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("published a busy or unauthorized port")
		}
	}
	l, err := net.Listen("tcp", funnelAddr)
	if err != nil {
		t.Skip("port 8944 already occupied")
	}
	refused("8944")
	l.Close()
	write("serve", `{"TCP":{"10000":{"HTTPS":true}}}`)
	refused("10000")
	write("serve", "{}")
	write("status", `{"Self":{"CapMap":{}}}`)
	refused("approve it")
	if answers(t.Context(), n.Me().Address, 10000) {
		t.Skip("port 10000 already occupied")
	}
	write("status", allowedFunnel)
	gateway := exec.Command(node.Program(), "admin", "gateway")
	if err := gateway.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if gateway.ProcessState == nil {
			gateway.Process.Kill()
			gateway.Wait()
		}
	}()
	var pid int
	w.Wait("foreground Funnel", func() bool {
		data, _ := os.ReadFile(filepath.Join(dir, "pid"))
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return pid > 0
	})
	if b, _ := os.ReadFile(filepath.Join(dir, "call")); string(b) != "funnel --https=10000 http://127.0.0.1:8944\n" {
		t.Fatal("wrong Funnel command")
	}
	if other, err := net.Listen("tcp", funnelAddr); err == nil {
		other.Close()
		t.Fatal("Funnel started without owning 8944")
	}
	if err := gateway.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	gateway.Wait()
	w.Wait("Funnel to exit after gateway kill", func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })
	w.Wait("the gateway to release 8944", func() bool {
		l, err := net.Listen("tcp", funnelAddr)
		if err != nil {
			return false
		}
		l.Close()
		return true
	})
}
