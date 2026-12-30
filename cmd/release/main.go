// The program release builds what a release of LYNK consists of, into dist/. See docs/design.md.
//
//	go run ./cmd/release v1.2.3 [DIR]    with LYNK_SIGNING_KEY in the environment
//	go run ./cmd/release key             makes a new pair of keys
//
// The same in parts, so that GitHub builds the programs side by side and only the last part has the signing key:
//
//	go run ./cmd/release build v1.2.3 linux/arm64    with LYNK_PUBLIC_KEY
//	go run ./cmd/release sign v1.2.3                 with LYNK_SIGNING_KEY and the four programs in dist/
package main

import (
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
)

const module = "github.com/getlynk/lynk"

var platforms = []string{"linux/amd64", "linux/arm64", "darwin/arm64", "darwin/amd64"}

func main() {
	args := append(os.Args[1:], "", "", "")
	var err error
	switch n := len(os.Args) - 1; {
	case n == 1 && args[0] == "key":
		var public ed25519.PublicKey
		var private ed25519.PrivateKey
		if public, private, err = ed25519.GenerateKey(nil); err == nil {
			fmt.Printf("LYNK_PUBLIC_KEY=%s\nLYNK_SIGNING_KEY=%s\n", base64.StdEncoding.EncodeToString(public), base64.StdEncoding.EncodeToString(private.Seed()))
		}
	case n == 3 && args[0] == "build":
		err = program(args[1], args[2], "dist", os.Getenv("LYNK_PUBLIC_KEY"))
	case n == 2 && args[0] == "sign":
		err = sign(args[1], "dist")
	case n == 1:
		err = release(args[0], "dist")
	case n == 2:
		err = release(args[0], args[1])
	default:
		err = errors.New("usage: go run ./cmd/release VERSION [DIR] | build VERSION PLATFORM | sign VERSION | key")
	}
	if err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "release:", err)
	os.Exit(1)
}

func release(version, dir string) error {
	_, public, err := signer()
	if err != nil {
		return err
	}
	failed := make([]error, len(platforms))
	var wait sync.WaitGroup
	for i, p := range platforms {
		wait.Go(func() { failed[i] = program(version, p, dir, public) })
	}
	wait.Wait()
	if err := errors.Join(failed...); err != nil {
		return err
	}
	return sign(version, dir)
}

func signer() (ed25519.PrivateKey, string, error) {
	seed, err := base64.StdEncoding.DecodeString(os.Getenv("LYNK_SIGNING_KEY"))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, "", errors.New("LYNK_SIGNING_KEY is missing or damaged")
	}
	key := ed25519.NewKeyFromSeed(seed)
	public := base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	// Installed programs trust one key only. A release signed with another would cut all of them off.
	if want := os.Getenv("LYNK_PUBLIC_KEY"); want != "" && want != public {
		return nil, "", errors.New("LYNK_SIGNING_KEY is not the key of LYNK_PUBLIC_KEY, which installed programs trust")
	}
	return key, public, nil
}

func packed(platform string) string {
	return "lynk-" + strings.ReplaceAll(platform, "/", "-") + ".gz"
}

// program builds for one platform. The program trusts updates that are signed with the key of public.
func program(version, platform, dir, public string) error {
	if !regexp.MustCompile(`^v\d+\.\d+\.\d+(-[a-z0-9.]+)?$`).MatchString(version) {
		return fmt.Errorf("%q is no version such as v1.2.3", version)
	}
	if !slices.Contains(platforms, platform) {
		return fmt.Errorf("%q is none of %s", platform, strings.Join(platforms, ", "))
	}
	if public == "" {
		return errors.New("LYNK_PUBLIC_KEY is missing")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	flags := fmt.Sprintf("-s -w -X %[1]s/internal/node.Version=%[2]s -X %[1]s/internal/node.PublicKey=%[3]s -X %[1]s/internal/telemetry.Key=%[4]s",
		module, version, public, os.Getenv("LYNK_POSTHOG_KEY"))
	system, arch, _ := strings.Cut(platform, "/")
	at := filepath.Join(dir, strings.TrimSuffix(packed(platform), ".gz"))
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags", flags, "-o", at, "./cmd/lynk")
	cmd.Env = append(os.Environ(), "GOOS="+system, "GOARCH="+arch, "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w\n%s", platform, err, out)
	}
	defer os.Remove(at)
	b, err := os.ReadFile(at)
	if err != nil {
		return err
	}
	var small bytes.Buffer
	z, _ := gzip.NewWriterLevel(&small, gzip.DefaultCompression)
	if _, err := z.Write(b); err != nil {
		return err
	}
	if err := z.Close(); err != nil {
		return err
	}
	return os.WriteFile(at+".gz", small.Bytes(), 0o644)
}

// sign adds the signed checksums, the licences and the install script to the programs in dir.
func sign(version, dir string) error {
	key, public, err := signer()
	if err != nil {
		return err
	}
	list := []byte("lynk " + version + "\n")
	for _, p := range platforms {
		small, err := os.ReadFile(filepath.Join(dir, packed(p)))
		if err != nil {
			return err
		}
		z, err := gzip.NewReader(bytes.NewReader(small))
		if err != nil {
			return err
		}
		b, err := io.ReadAll(z)
		if err != nil {
			return err
		}
		if !bytes.Contains(b, []byte(public)) || !bytes.Contains(b, []byte(version)) {
			return fmt.Errorf("%s is of another version, or trusts another key", packed(p))
		}
		list = fmt.Appendf(list, "%x  %s\n%x  %s\n", sha256.Sum256(b), strings.TrimSuffix(packed(p), ".gz"), sha256.Sum256(small), packed(p))
	}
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
