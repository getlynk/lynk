// Package testnet is a whole network on one computer, for tests: each machine has a home folder and a port of its own.
package testnet

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

func init() {
	node.Retry = 50 * time.Millisecond
	node.Shutdown = 100 * time.Millisecond
	node.CloseOnShutdown = true
	os.Setenv("TMPDIR", node.Real(os.TempDir())) // behind a link on a Mac. Homes have one spelling, see node.Real
}

// Net has machines "one" (the hub), "two" and so on.
type Net struct {
	T           *testing.T
	Node        map[string]*node.Node
	mu          sync.Mutex
	cancels     map[string]context.CancelFunc
	dones       map[string]chan error
	cleanupOnce sync.Once
}

// New makes the machines and their settings. Nothing runs yet; see Start.
func New(t *testing.T, names ...string) *Net {
	t.Helper()
	w := &Net{
		T:       t,
		Node:    map[string]*node.Node{},
		cancels: map[string]context.CancelFunc{},
		dones:   map[string]chan error{},
	}
	id := node.Identity{Key: node.NewKey()}
	var files settings.Files
	for i, name := range names {
		at := Address(t)
		m := settings.Machine{Name: name, Address: at, Host: name + ".example.ts.net", AlwaysOn: true}
		n := &node.Node{Home: filepath.Join(t.TempDir(), name)}
		if id.Name = name; i == 0 {
			id.Hub = at
			r, err := settings.Create(t.Context(), n.Data("settings"), settings.Network{Name: "test", Hub: name}, m)
			if err != nil {
				t.Fatal(err)
			}
			if files, err = r.Load(t.Context()); err != nil {
				t.Fatal(err)
			}
		} else {
			hub := settings.Repo{Dir: w.Node[names[0]].Data("settings")}
			var err error
			if files, err = hub.Save(t.Context(), settings.Change{Base: files.Rev, By: name, Why: "join",
				Files: map[string]string{"machines/" + name + ".yaml": settings.Encode(m)}}); err != nil {
				t.Fatal(err)
			}
		}
		if err := n.Become(id); err != nil {
			t.Fatal(err)
		}
		w.Node[name] = n
	}
	for name := range w.Node {
		w.reopen(name, &files)
	}
	return w
}

// Address is free, and stays free while a test stops and starts what listens there: it is outside the range from which the
// system gives ports to outgoing connections.
func Address(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(os.TempDir(), fmt.Sprintf("lynk-test-%d-ports", os.Getuid()))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		port := 12000 + rand.IntN(17000)
		// Several test programs run side by side: a lock says that the port is taken while nothing listens on it.
		lock, err := os.OpenFile(filepath.Join(dir, fmt.Sprint(port)), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			if free(port) {
				t.Cleanup(func() { lock.Close() })
				return fmt.Sprintf("127.0.0.1:%d", port)
			}
		}
		lock.Close()
	}
	t.Fatal("no free port")
	return ""
}

// free says whether a daemon can listen on a port. A program that starts has a copy of every open port until it really
// runs, so a port can stay taken a little longer. The lock keeps programs from starting while this one is open.
func free(port int) bool {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	s, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		return false
	}
	defer syscall.Close(s)
	return syscall.SetsockoptInt(s, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1) == nil &&
		syscall.Bind(s, &syscall.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}}) == nil
}

// reopen reads a machine from its folder again, as a new process would.
func (w *Net) reopen(name string, files *settings.Files) {
	n := w.Node[name]
	if files != nil {
		if err := node.WriteJSON(n.Data("settings.json"), files); err != nil {
			w.T.Fatal(err)
		}
	}
	again, err := node.OpenAt(n.Home)
	if err != nil {
		w.T.Fatal(err)
	}
	w.Node[name] = again
}

// Start runs the daemon of a machine until the test ends or Stop. Hook gets it before it serves: call the Start of a module.
func (w *Net) Start(name string, hook func(*node.Daemon)) *node.Daemon {
	w.T.Helper()
	if p := Program(w.T); os.Getenv("LYNK_PROGRAM") != p {
		w.T.Setenv("LYNK_PROGRAM", p)
	}
	w.reopen(name, nil)
	d := node.NewDaemon(w.Node[name])
	if hook != nil {
		hook(d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Serve(ctx) }()
	w.mu.Lock()
	w.cancels[name] = cancel
	w.dones[name] = done
	w.mu.Unlock()
	w.cleanupOnce.Do(func() {
		w.T.Cleanup(func() {
			w.mu.Lock()
			cancels := w.cancels
			dones := w.dones
			w.cancels = map[string]context.CancelFunc{}
			w.dones = map[string]chan error{}
			w.mu.Unlock()
			for _, c := range cancels {
				c()
			}
			if len(cancels) > 0 {
				node.CloseIdle()
			}
			for n, ch := range dones {
				if err := <-ch; err != nil {
					w.T.Errorf("%s: %v", n, err)
				}
			}
		})
	})
	w.Wait("the daemon of "+name, func() bool {
		return d.JSON(context.Background(), name, "GET", "/look", nil, nil) == nil
	})
	return d
}

func (w *Net) Stop(name string) {
	w.mu.Lock()
	cancel := w.cancels[name]
	done := w.dones[name]
	delete(w.cancels, name)
	delete(w.dones, name)
	w.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	node.CloseIdle()
	if err := <-done; err != nil {
		w.T.Errorf("%s: %v", name, err)
	}
	m, err := w.Node[name].Settings().Machine(name)
	if err != nil { // it left the network
		return
	}
	_, port, _ := net.SplitHostPort(m.Address)
	n, _ := strconv.Atoi(port)
	w.Wait("the port of "+name, func() bool { return free(n) })
}

// Wait fails the test when something does not come true within ten seconds.
func (w *Net) Wait(what string, ok func() bool) {
	w.T.Helper()
	pause := time.Millisecond
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); {
		if ok() {
			return
		}
		time.Sleep(pause)
		pause = min(pause*2, 20*time.Millisecond)
	}
	w.T.Fatalf("waited too long for %s", what)
}

func treeStamp(root string) string {
	h := sha256.New()
	for _, name := range []string{"go.mod", "go.sum", "cmd", "internal", "web", "skills"} {
		full := filepath.Join(root, name)
		_ = filepath.WalkDir(full, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			if info, err := d.Info(); err == nil {
				fmt.Fprintf(h, "%s:%d:%d\n", path, info.Size(), info.ModTime().UnixNano())
			}
			return nil
		})
	}
	return fmt.Sprintf("%x", h.Sum(nil))[:12]
}

var build = sync.OnceValues(func() (string, error) {
	if p := os.Getenv("LYNK_TEST_PROGRAM"); p != "" {
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	_, here, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(here), "..", "..")
	// One place for each checkout. Several test programs may build it at the same time, so a lock shares one build.
	dir := filepath.Join(os.TempDir(), fmt.Sprintf("lynk-test-%d-%x", os.Getuid(), sha256.Sum256([]byte(root)))[:30])
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "build.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return "", err
	}
	if entries, err := os.ReadDir(dir); err == nil {
		cutoff := time.Now().Add(-time.Hour)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "lynk-") {
				if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
					_ = os.Remove(filepath.Join(dir, e.Name()))
				}
			}
		}
	}
	p := filepath.Join(dir, "lynk-"+treeStamp(root))
	if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
		return p, nil
	}
	fresh := fmt.Sprintf("%s-%d", p, os.Getpid())
	defer os.Remove(fresh)
	cmd := exec.Command("go", "build", "-o", fresh, "./cmd/lynk")
	cmd.Dir, cmd.Stderr = root, os.Stderr
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return p, os.Rename(fresh, p)
})

// Program is the real `lynk`, built from this checkout.
func Program(t *testing.T) string {
	t.Helper()
	p, err := build()
	if err != nil {
		t.Fatal(err)
	}
	return p
}
