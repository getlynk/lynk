package site

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/testnet"
)

func TestProxyAndFiles(t *testing.T) {
	t.Parallel()
	n := testnet.New(t, "one").Node["one"]
	s := Site{Name: "demo", On: "one", Kind: "proxy", Port: 8500}
	for _, addr := range []string{"127.0.0.1:3773", "127.0.0.1:8443", "127.0.0.1:08940", "0.0.0.0:8940", "one.example.ts.net:8940", "[::1]:8941", "127.0.0.1:8942", "localhost:3773", "example.org:8080", "[::ffff:127.0.0.1]:8940"} {
		s.To = addr
		if validate(n.Settings(), s) == nil {
			t.Fatal(addr)
		}
	}
	for _, p := range []int{8444, 8445, 8940, 8941, 8942, 8943, 2019} {
		if sitePort(p) {
			t.Fatal("allowed a control port")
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
	t.Parallel()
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
