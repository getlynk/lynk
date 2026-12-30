// Package machines walks through LYNK as somebody does who has never seen it, on two fresh Linux machines: containers that boot
// systemd. They get LYNK from a release signed for the current architecture. The program standin plays Tailscale, T3 Code and GitHub.
//
//	LYNK_MACHINES=1 go test ./test/machines -count=1 -v -timeout 5m
//	                                                  before a release, needs Docker with cgroup 2.
//	                                                  Without -count=1 Go may show the result of an older run
//	LYNK_MACHINES=keep …                              leaves the machines running, to look around
//	LYNK_MACHINES=again … -run TestMachines/site      repeat a part on machines kept before uninstall
package machines

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// played are the addresses that the stand-in answers for.
var played = []string{"github.com", "tailscale.com", "login.tailscale.com", "controlplane.tailscale.com", "t3.codes"}

type world struct {
	t             *testing.T
	dir           string
	key           ssh.Signer
	signer        ed25519.PrivateKey
	prefix, image string
}

func docker(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		err = fmt.Errorf("docker %s: %w\n%s", strings.Join(args[:min(3, len(args))], " "), err, out)
	}
	return strings.TrimSpace(string(out)), err
}
func (w *world) docker(args ...string) string {
	w.t.Helper()
	out, err := docker(w.t.Context(), args...)
	if err != nil {
		w.t.Fatal(err)
	}
	return out
}

// clean removes everything with our prefix, and nothing else.
func (w *world) clean() {
	ctx := context.Background()
	for _, kind := range []struct{ list, rm []string }{
		{[]string{"ps", "-aq", "--filter", "name=^" + w.prefix}, []string{"rm", "-fv"}},
		{[]string{"volume", "ls", "-q", "--filter", "name=^" + w.prefix}, []string{"volume", "rm"}},
		{[]string{"network", "ls", "-q", "--filter", "name=^" + w.prefix}, []string{"network", "rm"}},
	} {
		ids, err := docker(ctx, kind.list...)
		if err == nil && ids != "" {
			_, err = docker(ctx, append(kind.rm, strings.Fields(ids)...)...)
		}
		if err != nil {
			w.t.Error(err)
		}
	}
}

func (w *world) write(name string, b []byte) string {
	w.t.Helper()
	p := filepath.Join(w.dir, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, b, 0o644)); err != nil {
		w.t.Fatal(err)
	}
	return p
}

func newWorld(t *testing.T) *world {
	t.Helper()
	kept := filepath.Join(os.TempDir(), "lynk-walk-kept")
	w := &world{t: t, dir: kept}
	var id [4]byte
	rand.Read(id[:])
	w.prefix = fmt.Sprintf("lynk-walk-%x-", id)
	switch os.Getenv("LYNK_MACHINES") {
	case "again":
		b, err := os.ReadFile(filepath.Join(kept, "prefix"))
		if err != nil || !regexp.MustCompile("^lynk-walk-[0-9a-f]{8}-$").Match(b) {
			t.Fatal("no valid kept prefix", err)
		}
		w.prefix = string(b)
		raw, err := os.ReadFile(filepath.Join(kept, "ssh"))
		if err != nil {
			t.Fatal(err)
		}
		if w.key, err = ssh.ParsePrivateKey(raw); err != nil {
			t.Fatal(err)
		}
		return w
	case "keep":
		if err := os.Mkdir(kept, 0o700); err != nil {
			t.Fatal(err)
		}
		w.write("prefix", []byte(w.prefix))
	default:
		w.dir = t.TempDir()
		t.Cleanup(w.clean)
	}
	// Keys for this run only.
	_, private, _ := ed25519.GenerateKey(rand.Reader)
	w.key, _ = ssh.NewSignerFromKey(private)
	block, _ := ssh.MarshalPrivateKey(private, "")
	w.write("ssh", pem.EncodeToMemory(block))
	_ = os.Chmod(filepath.Join(w.dir, "ssh"), 0o600)
	w.write("authorized_keys", ssh.MarshalAuthorizedKey(w.key.PublicKey()))
	_, w.signer, _ = ed25519.GenerateKey(rand.Reader)
	w.authority()
	recipe, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	w.image = fmt.Sprintf("lynk-walk-debian-%.6x", sha256.Sum256(recipe))

	var wait sync.WaitGroup
	failed := make([]error, 4)
	wait.Go(func() {
		cmd := exec.Command("go", "build", "-o", filepath.Join(w.dir, "standin"), "./standin")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			failed[0] = fmt.Errorf("%w\n%s", err, out)
		}
	})
	wait.Go(func() {
		if _, err := docker(t.Context(), "image", "inspect", w.image); err != nil {
			_, failed[1] = docker(t.Context(), "build", "-q", "-t", w.image, ".")
		}
	})
	wait.Go(func() { failed[2] = w.release("v0.1.0") })
	wait.Go(func() { failed[3] = w.release("v0.1.1") })
	wait.Wait()
	if err := errors.Join(failed...); err != nil {
		t.Fatal(err)
	}
	w.latest("v0.1.0")

	w.docker("network", "create", w.prefix+"net")
	w.docker("volume", "create", w.prefix+"state")
	args := []string{"run", "-d", "--name", w.prefix + "internet", "--network", w.prefix + "net", "--memory", "256m", "--cpus", "0.5", "-v", w.dir + "/ca:/ca:ro", "-v", w.dir + "/releases:/releases:ro",
		"-v", w.dir + "/standin:/internet:ro", "-v", w.prefix + "state:/state"}
	w.docker(append(args, w.image, "/internet")...)
	return w
}

func (w *world) authority() {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "LYNK test"}, NotBefore: time.Now().AddDate(0, 0, -30), NotAfter: time.Now().AddDate(0, 0, 90),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		w.t.Fatal(err)
	}
	raw, _ := x509.MarshalECPrivateKey(key)
	w.write("ca/ca.crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	w.write("ca/ca.key", pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: raw}))
}

// Build just the Linux program used by these containers, with cmd/release's signed manifest.
func (w *world) release(version string) error {
	dir := filepath.Join(w.dir, "releases", version)
	name := "lynk-linux-" + runtime.GOARCH
	at := filepath.Join(dir, name)
	public := base64.StdEncoding.EncodeToString(w.signer.Public().(ed25519.PublicKey))
	const node = "github.com/getlynk/lynk/internal/node."
	flags := "-s -w -X " + node + "Version=" + version + " -X " + node + "PublicKey=" + public
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags", flags, "-o", at, "./cmd/lynk")
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "GOOS=linux", "CGO_ENABLED=0", "GOARCH="+runtime.GOARCH)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("release %s: %w\n%s", version, err, out)
	}
	defer os.Remove(at)
	b, err := os.ReadFile(at)
	if err != nil {
		return err
	}
	var small bytes.Buffer
	z := gzip.NewWriter(&small)
	if _, err = z.Write(b); err != nil {
		return err
	}
	if err = z.Close(); err != nil {
		return err
	}
	list := fmt.Appendf(nil, "lynk %s\n%x  %s\n%x  %s.gz\n", version, sha256.Sum256(b), name, sha256.Sum256(small.Bytes()), name)
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(w.signer, list)) + "\n"
	script, err := os.ReadFile("../../install.sh")
	if err != nil {
		return err
	}
	return errors.Join(
		os.WriteFile(at+".gz", small.Bytes(), 0o644),
		os.WriteFile(filepath.Join(dir, "checksums.txt"), list, 0o644),
		os.WriteFile(filepath.Join(dir, "checksums.txt.sig"), []byte(sig), 0o644),
		os.WriteFile(filepath.Join(dir, "install"), script, 0o755))
}
func (w *world) latest(version string) { w.write("releases/latest", []byte(version)) }

// machine is a computer that somebody uses over SSH.
type machine struct {
	*world
	name string
}

func (m *machine) at() string { return m.prefix + m.name }
func (m *machine) create(internet string) error {
	args := []string{"run", "-d"}
	for _, host := range played { // fixed, so that nothing ever asks the real ones, also while the stand-in is off
		args = append(args, "--add-host", host+":"+internet)
	}
	_, err := docker(m.t.Context(), append(args, "--name", m.at(), "--hostname", m.name, "--network", m.prefix+"net", "--privileged", "--cgroupns=private",
		"--memory", "2g", "--memory-swap", "2g", "--cpus", "1.7", "--pids-limit", "2000", "--tmpfs", "/run", "--tmpfs", "/tmp", "-v", "/var/lib/docker", "-v", "/var/lib/containerd",
		"-p", "127.0.0.1::22", "-v", m.dir+"/ca/ca.crt:/test-ca.crt:ro", "-v", m.dir+"/authorized_keys:/test-key:ro", m.image)...)
	if err != nil {
		return err
	}
	_, err = docker(m.t.Context(), "exec", m.at(), "sh", "-ec", `cp /test-ca.crt /usr/local/share/ca-certificates/
update-ca-certificates
install -d -m 700 -o sam -g sam /home/sam/.ssh
install -m 600 -o sam -g sam /test-key /home/sam/.ssh/authorized_keys`)
	if err != nil {
		return err
	}
	for end := time.Now().Add(time.Minute); ; time.Sleep(300 * time.Millisecond) {
		c, err := m.dial()
		if err == nil {
			return c.Close()
		}
		if time.Now().After(end) {
			return err
		}
	}
}

func (w *world) until(what string, limit time.Duration, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(limit); !ok(); time.Sleep(300 * time.Millisecond) {
		if time.Now().After(end) {
			w.t.Fatalf("waited too long for %s", what)
		}
	}
}
func (m *machine) dial() (*ssh.Client, error) {
	port, err := docker(m.t.Context(), "port", m.at(), "22/tcp")
	if err != nil {
		return nil, err
	}
	return ssh.Dial("tcp", port, &ssh.ClientConfig{User: "sam", Auth: []ssh.AuthMethod{ssh.PublicKeys(m.key)}, HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second})
}

// sh runs a line in a new sign-in without a terminal and gives what it printed and its exit code.
func (m *machine) sh(line string) (string, int) {
	m.t.Helper()
	c, err := m.dial()
	if err != nil {
		m.t.Fatal(err)
	}
	defer c.Close()
	s, err := c.NewSession()
	if err != nil {
		m.t.Fatal(err)
	}
	out, err := s.CombinedOutput("bash -lc " + quote(line))
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		return string(out), exit.ExitStatus()
	} else if err != nil {
		return string(out) + err.Error(), -1
	}
	return string(out), 0
}
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// do is sh for a line that must end with this code.
func (m *machine) do(code int, line string) string {
	m.t.Helper()
	out, got := m.sh(line)
	if got != code {
		m.t.Fatalf("%s: %s\nexit %d, not %d\n%s", m.name, line, got, code, out)
	}
	return out
}

// terminal is an open window with a shell in it.
type terminal struct {
	m    *machine
	c    *ssh.Client
	s    *ssh.Session
	in   io.Writer
	mu   sync.Mutex
	all  bytes.Buffer
	read int
}

func (m *machine) terminal() *terminal {
	m.t.Helper()
	c, err := m.dial()
	if err != nil {
		m.t.Fatal(err)
	}
	s, err := c.NewSession()
	if err != nil {
		m.t.Fatal(err)
	}
	t := &terminal{m: m, c: c, s: s}
	s.Stdout, s.Stderr = t, t
	t.in, _ = s.StdinPipe()
	if err := errors.Join(s.RequestPty("xterm", 50, 120, ssh.TerminalModes{ssh.ECHO: 1}), s.Shell()); err != nil {
		m.t.Fatal(err)
	}
	t.expect(`\$ $`, 10*time.Second)
	return t
}
func (t *terminal) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.all.Write(b)
}

var escapes = regexp.MustCompile("\x1b\\[[0-9;?]*[a-zA-Z]|\x1b\\][^\a\x1b]*(\a|\x1b\\\\)|\r")

// expect waits until something new on the screen matches, and gives everything up to there.
func (t *terminal) expect(pattern string, limit time.Duration) string {
	t.m.t.Helper()
	re := regexp.MustCompile(pattern)
	for end := time.Now().Add(limit); ; time.Sleep(30 * time.Millisecond) {
		t.mu.Lock()
		text := escapes.ReplaceAllString(t.all.String(), "")
		fresh := text[min(t.read, len(text)):]
		at := re.FindStringIndex(fresh)
		if at != nil {
			t.read += at[1]
		}
		t.mu.Unlock()
		if at != nil {
			return fresh[:at[1]]
		}
		if time.Now().After(end) {
			t.m.t.Fatalf("%s: no %q on the screen within %s:\n%s", t.m.name, pattern, limit, fresh)
		}
	}
}
func (t *terminal) send(s string) { _, _ = io.WriteString(t.in, s) }
func (t *terminal) close()        { t.s.Close(); t.c.Close() }
