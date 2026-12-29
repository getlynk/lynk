// Package machines walks through LYNK as somebody does who has never seen it, on two fresh Linux machines: containers that boot
// systemd. They get LYNK from a release that cmd/release builds. The program standin plays Tailscale, T3 Code and GitHub.
//
//	LYNK_MACHINES=1 go test ./test/machines -count=1 -v -timeout 40m
//	                                                  before a release, a quarter of an hour; needs Docker with cgroup 2.
//	                                                  Without -count=1 Go may show the result of an older run
//	LYNK_MACHINES=keep …                              leaves the machines running, to look around
//	LYNK_MACHINES=again … -run TestMachines/update    one part again, on the machines that were kept
package machines

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

const prefix = "lynk-first-"

// played are the addresses that the stand-in answers for.
var played = []string{"github.com", "tailscale.com", "login.tailscale.com", "controlplane.tailscale.com", "t3.codes"}

type world struct {
	t    *testing.T
	dir  string
	key  ssh.Signer
	seed string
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
func clean() {
	ctx := context.Background()
	for _, kind := range []struct{ list, rm []string }{
		{[]string{"ps", "-aq", "--filter", "name=^" + prefix}, []string{"rm", "-fv"}},
		{[]string{"volume", "ls", "-q", "--filter", "name=^" + prefix}, []string{"volume", "rm"}},
		{[]string{"network", "ls", "-q", "--filter", "name=^" + prefix}, []string{"network", "rm"}},
	} {
		if ids, err := docker(ctx, kind.list...); err == nil && ids != "" {
			_, _ = docker(ctx, append(kind.rm, strings.Fields(ids)...)...)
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
	kept := filepath.Join(os.TempDir(), prefix+"kept")
	w := &world{t: t, dir: kept}
	switch os.Getenv("LYNK_MACHINES") {
	case "again":
		raw, err := os.ReadFile(filepath.Join(w.dir, "ssh"))
		if err != nil {
			t.Fatal("nothing was kept", err)
		}
		if w.key, err = ssh.ParsePrivateKey(raw); err != nil {
			t.Fatal(err)
		}
		seed, _ := os.ReadFile(filepath.Join(w.dir, "signing-key"))
		w.seed = string(seed)
		return w
	case "keep":
		clean()
		_ = os.RemoveAll(kept)
	default:
		clean()
		w.dir = t.TempDir()
		t.Cleanup(clean)
	}
	// Keys for this run only.
	_, private, _ := ed25519.GenerateKey(rand.Reader)
	w.key, _ = ssh.NewSignerFromKey(private)
	block, _ := ssh.MarshalPrivateKey(private, "")
	w.write("ssh", pem.EncodeToMemory(block))
	_ = os.Chmod(filepath.Join(w.dir, "ssh"), 0o600)
	w.write("authorized_keys", ssh.MarshalAuthorizedKey(w.key.PublicKey()))
	seed := make([]byte, 32)
	_, _ = rand.Read(seed)
	w.seed = base64.StdEncoding.EncodeToString(seed)
	w.write("signing-key", []byte(w.seed))
	w.authority()

	var wait sync.WaitGroup
	failed := make([]error, 4)
	wait.Go(func() {
		cmd := exec.Command("go", "build", "-o", filepath.Join(w.dir, "standin"), "./standin")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			failed[0] = fmt.Errorf("%w\n%s", err, out)
		}
	})
	for i, base := range [][]string{{"debian", "debian:13", "NOPASSWD:"}, {"fedora", "fedora:43", ""}} {
		wait.Go(func() {
			_, failed[i+1] = docker(t.Context(), "build", "-q", "-t", prefix+base[0], "--build-arg", "BASE="+base[1], "--build-arg", "SUDO="+base[2], ".")
		})
	}
	wait.Go(func() { failed[3] = w.release("v0.1.0", "") })
	wait.Wait()
	if err := errors.Join(failed...); err != nil {
		t.Fatal(err)
	}
	w.latest("v0.1.0")
	w.repository("you/shop")
	w.docker("network", "create", prefix+"net")
	w.docker("volume", "create", prefix+"state")
	args := []string{"run", "-d", "--name", prefix + "internet", "--network", prefix + "net", "--memory", "256m", "--cpus", "0.5", "-v", w.dir + "/ca:/ca:ro", "-v", w.dir + "/releases:/releases:ro",
		"-v", w.dir + "/standin:/internet:ro", "-v", prefix + "state:/state"}
	w.docker(append(args, prefix+"debian", "/internet")...)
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

// release builds a version as cmd/release does for GitHub. Overlay replaces source files for it, as `go build -overlay` does.
func (w *world) release(version, overlay string) error {
	dir := filepath.Join(w.dir, "releases", version)
	cmd := exec.Command("go", "run", "./cmd/release", version, dir)
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "LYNK_SIGNING_KEY="+w.seed, "LYNK_POSTHOG_KEY=")
	if overlay != "" {
		cmd.Env = append(cmd.Env, "GOFLAGS=-overlay="+overlay)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("release %s: %w\n%s", version, err, out)
	}
	return nil
}

// next makes a later version, once. Main replaces cmd/lynk/main.go in it.
func (w *world) next(version, main string) string {
	w.t.Helper()
	if _, err := os.Stat(filepath.Join(w.dir, "releases", version, "checksums.txt")); err == nil {
		return version
	}
	overlay := ""
	if main != "" {
		at, _ := filepath.Abs("../../cmd/lynk/main.go")
		b, _ := json.Marshal(map[string]any{"Replace": map[string]string{at: w.write("overlay/main.go", []byte(main))}})
		overlay = w.write("overlay/overlay.json", b)
	}
	if err := w.release(version, overlay); err != nil {
		w.t.Fatal(err)
	}
	return version
}

// Give the checkout an older commit that an isolated review must not see.
func (w *world) repository(name string) {
	w.t.Helper()
	from, to := filepath.Join(w.dir, "repos", name), filepath.Join(w.dir, "releases/repos", name)
	w.write("repos/"+name+"/README.md", []byte("# Shop\n"))
	w.write("repos/"+name+"/.gitignore", []byte(".env\n"))
	for _, args := range [][]string{{"init", "-q", "-b", "main", from},
		{"-C", from, "-c", "user.name=Sam", "-c", "user.email=sam@example.com", "commit", "--allow-empty", "-qm", "First"},
		{"-C", from, "add", "."}, {"-C", from, "-c", "user.name=Sam", "-c", "user.email=sam@example.com", "commit", "-qm", "Add shop"},
		{"clone", "-q", "--bare", from, to}, {"-C", to, "update-server-info"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			w.t.Fatalf("git %s: %s", args, out)
		}
	}
}
func (w *world) latest(version string) { w.write("releases/latest", []byte(version)) }

// machine is a computer that somebody uses over SSH.
type machine struct {
	*world
	name, image string
}

func (w *world) machine(name, image string) *machine {
	w.t.Helper()
	m := &machine{w, name, image}
	if os.Getenv("LYNK_MACHINES") != "again" {
		m.create()
	}
	return m
}

// fresh is a machine that a part makes for itself.
func (w *world) fresh(name, image string) *machine {
	w.t.Helper()
	_, _ = docker(w.t.Context(), "rm", "-fv", prefix+name)
	m := &machine{w, name, image}
	m.create()
	return m
}
func (m *machine) at() string { return prefix + m.name }
func (m *machine) create() {
	m.t.Helper()
	args := []string{"run", "-d"}
	internet := m.docker("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", prefix+"internet")
	for _, host := range played { // fixed, so that nothing ever asks the real ones, also while the stand-in is off
		args = append(args, "--add-host", host+":"+internet)
	}
	m.docker(append(args, "--name", m.at(), "--hostname", m.name, "--network", prefix+"net", "--privileged", "--cgroupns=private",
		"--memory", "2g", "--memory-swap", "2g", "--cpus", "1.7", "--pids-limit", "2000", "--tmpfs", "/run", "--tmpfs", "/tmp", "-v", "/var/lib/docker", "-v", "/var/lib/containerd",
		"-p", "127.0.0.1::22", "-v", m.dir+"/ca/ca.crt:/test-ca.crt:ro", "-v", m.dir+"/authorized_keys:/test-key:ro", prefix+m.image)...)
	m.root(`if command -v update-ca-certificates >/dev/null; then cp /test-ca.crt /usr/local/share/ca-certificates/ && update-ca-certificates
else cp /test-ca.crt /etc/pki/ca-trust/source/anchors/ && update-ca-trust; fi
install -d -m 700 -o sam -g sam /home/sam/.ssh && install -m 600 -o sam -g sam /test-key /home/sam/.ssh/authorized_keys`)
	m.up()
}

// root is what somebody does with the machine from outside of LYNK.
func (m *machine) root(script string) string {
	m.t.Helper()
	return m.docker("exec", m.at(), "sh", "-ec", script)
}
func (m *machine) stop()  { m.t.Helper(); m.docker("stop", "-t", "30", m.at()) }
func (m *machine) start() { m.t.Helper(); m.docker("start", m.at()); m.up() }

// up waits until one can sign in.
func (m *machine) up() {
	m.t.Helper()
	m.until("SSH on "+m.name, time.Minute, func() bool {
		c, err := m.dial()
		if err == nil {
			c.Close()
		}
		return err == nil
	})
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
	return m.shInput(line, "")
}

func (m *machine) shInput(line, input string) (string, int) {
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
	s.Stdin = strings.NewReader(input)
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
func (t *terminal) screen() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return escapes.ReplaceAllString(t.all.String(), "")
}
