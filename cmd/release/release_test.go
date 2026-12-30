package main

import (
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The whole way of a release: build, sign, install, with a damaged download and another program of the same name.
func TestReleaseAndInstall(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and installs the host program")
	}
	public, private, _ := ed25519.GenerateKey(nil)
	t.Setenv("LYNK_SIGNING_KEY", base64.StdEncoding.EncodeToString(private.Seed()))
	t.Chdir("../..")
	root := t.TempDir()
	dir := filepath.Join(root, "latest", "download")
	const version = "v1.2.3"
	host := runtime.GOOS + "/" + runtime.GOARCH
	key := base64.StdEncoding.EncodeToString(public)
	t.Setenv("LYNK_PUBLIC_KEY", key)
	if err := program(version, host, dir, key); err != nil {
		t.Fatal(err)
	}
	// sign checks the embedded key and version on every platform. Only the host runs.
	var stub bytes.Buffer
	z := gzip.NewWriter(&stub)
	if _, err := z.Write([]byte(key + " " + version)); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	for _, platform := range platforms {
		if platform != host {
			if err := os.WriteFile(filepath.Join(dir, packed(platform)), stub.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := sign(version, dir); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	signature, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(string(read("checksums.txt.sig"))))
	if !ed25519.Verify(public, read("checksums.txt"), signature) || !bytes.HasPrefix(read("checksums.txt"), []byte("lynk v1.2.3\n")) {
		t.Fatal("the checksums are not signed")
	}

	if b := read("licenses.txt"); !bytes.Contains(b, []byte("caddyserver/caddy")) || !bytes.Contains(b, []byte("Apache License")) {
		t.Fatal("licence texts are missing")
	}
	if err := sign("v1.2.4", dir); err == nil || !strings.Contains(err.Error(), "another version") {
		t.Fatal("signed programs of another version", err)
	}
	t.Setenv("LYNK_PUBLIC_KEY", "another")
	if release("v1.2.4", t.TempDir()) == nil {
		t.Fatal("signed with a key that nobody trusts")
	}

	server := httptest.NewServer(http.FileServer(http.Dir(root)))
	defer server.Close()
	install := func(home string) (string, error) {
		cmd := exec.Command("sh", "install.sh")
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "LYNK_FROM=" + server.URL, "LYNK_SETUP=no", "TMPDIR=" + t.TempDir()}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	home := t.TempDir()
	old := []byte("#!/bin/sh\necho lynk v0.0.1\n")
	os.MkdirAll(home+"/.local/bin", 0o755)
	os.WriteFile(home+"/.local/bin/lynk", old, 0o755)
	for range 2 { // again is an update
		if out, err := install(home); err != nil || !strings.Contains(out, "lynk v1.2.3 is at "+home) {
			t.Fatal(out, err)
		}
	}
	if b, err := os.ReadFile(home + "/.local/bin/lynk.previous"); err != nil || !bytes.Equal(b, old) {
		t.Fatal("reinstall lost the previous version", err)
	}
	other := t.TempDir()
	os.MkdirAll(other+"/.local/bin", 0o755)
	os.WriteFile(other+"/.local/bin/lynk", []byte("#!/bin/sh\necho something else\n"), 0o755)
	if out, err := install(other); err == nil || !strings.Contains(out, "is another program") {
		t.Fatal(out, err)
	}
	packed, _ := filepath.Glob(filepath.Join(dir, "*.gz"))
	for _, p := range packed {
		os.WriteFile(p, []byte("damaged"), 0o644)
	}
	broken := t.TempDir()
	if out, err := install(broken); err == nil || !strings.Contains(out, "damaged") {
		t.Fatal(out, err)
	}
	if _, err := os.Stat(broken + "/.local/bin/lynk"); err == nil {
		t.Fatal("a damaged download was installed")
	}
}
