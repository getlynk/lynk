// The program release builds what a release of LYNK consists of, into dist/. See docs/design.md.
//
//	go run ./cmd/release v1.2.3 [DIR]    with LYNK_SIGNING_KEY in the environment
//	go run ./cmd/release key             makes a new pair of keys
package main

import (
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

const module = "github.com/getlynk/lynk"

var platforms = []string{"linux/amd64", "linux/arm64", "darwin/arm64", "darwin/amd64"}

func main() {
	if len(os.Args) != 2 && len(os.Args) != 3 {
		fail(errors.New("usage: go run ./cmd/release VERSION [DIR] | key"))
	}
	if os.Args[1] == "key" {
		public, private, err := ed25519.GenerateKey(nil)
		if err != nil {
			fail(err)
		}
		fmt.Printf("LYNK_PUBLIC_KEY=%s\nLYNK_SIGNING_KEY=%s\n", base64.StdEncoding.EncodeToString(public), base64.StdEncoding.EncodeToString(private.Seed()))
		return
	}
	if err := release(os.Args[1], append(os.Args[2:], "dist")[0]); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "release:", err)
	os.Exit(1)
}

func release(version, dir string) error {
	if !regexp.MustCompile(`^v\d+\.\d+\.\d+(-[a-z0-9.]+)?$`).MatchString(version) {
		return fmt.Errorf("%q is no version such as v1.2.3", version)
	}
	seed, err := base64.StdEncoding.DecodeString(os.Getenv("LYNK_SIGNING_KEY"))
	if err != nil || len(seed) != ed25519.SeedSize {
		return errors.New("LYNK_SIGNING_KEY is missing or damaged")
	}
	key := ed25519.NewKeyFromSeed(seed)
	public := base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	// Installed programs trust one key only. A release signed with another would cut all of them off.
	if want := os.Getenv("LYNK_PUBLIC_KEY"); want != "" && want != public {
		return errors.New("LYNK_SIGNING_KEY is not the key of LYNK_PUBLIC_KEY, which installed programs trust")
	}
	flags := fmt.Sprintf("-s -w -X %[1]s/internal/node.Version=%[2]s -X %[1]s/internal/node.PublicKey=%[3]s -X %[1]s/internal/telemetry.Key=%[4]s",
		module, version, public, os.Getenv("LYNK_POSTHOG_KEY"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	sums, failed := make([]string, len(platforms)), make([]error, len(platforms))
	var wait sync.WaitGroup
	for i, p := range platforms {
		wait.Go(func() { sums[i], failed[i] = program(p, dir, flags) })
	}
	wait.Wait()
	if err := errors.Join(failed...); err != nil {
		return err
	}
	list := []byte("lynk " + version + "\n" + strings.Join(sums, ""))
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(key, list)) + "\n"
	script, err := os.ReadFile("install.sh")
	if err != nil {
		return err
	}
	texts, err := licenses()
	if err != nil {
		return err
	}
	return errors.Join(
		os.WriteFile(filepath.Join(dir, "licenses.txt"), texts, 0o644),
		os.WriteFile(filepath.Join(dir, "checksums.txt"), list, 0o644),
		os.WriteFile(filepath.Join(dir, "checksums.txt.sig"), []byte(signature), 0o644),
		os.WriteFile(filepath.Join(dir, "install"), script, 0o755))
}

// program builds for one platform and returns its lines of the checksums.
func program(platform, dir, flags string) (string, error) {
	system, arch, _ := strings.Cut(platform, "/")
	name := "lynk-" + system + "-" + arch
	at := filepath.Join(dir, name)
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags", flags, "-o", at, "./cmd/lynk")
	cmd.Env = append(os.Environ(), "GOOS="+system, "GOARCH="+arch, "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%s: %w\n%s", platform, err, out)
	}
	defer os.Remove(at)
	b, err := os.ReadFile(at)
	if err != nil {
		return "", err
	}
	var packed bytes.Buffer
	z, _ := gzip.NewWriterLevel(&packed, gzip.BestCompression)
	if _, err := z.Write(b); err != nil {
		return "", err
	}
	if err := z.Close(); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x  %s\n%x  %s.gz\n", sha256.Sum256(b), name, sha256.Sum256(packed.Bytes()), name), os.WriteFile(at+".gz", packed.Bytes(), 0o644)
}
