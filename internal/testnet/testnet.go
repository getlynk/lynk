// Package testnet is a whole network on one computer, for tests: each machine has a home folder and a port of its own.
package testnet

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

func init() {
	node.Retry = 50 * time.Millisecond
	os.Setenv("TMPDIR", node.Real(os.TempDir())) // behind a link on a Mac. Homes have one spelling, see node.Real
}

// Net has machines "one" (the hub), "two" and so on.
type Net struct {
	T    *testing.T
	Node map[string]*node.Node
	stop map[string]func()
}

// New makes the machines and their settings. Nothing runs yet; see Start.
func New(t *testing.T, names ...string) *Net {
	t.Helper()
	w := &Net{T: t, Node: map[string]*node.Node{}, stop: map[string]func(){}}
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
			at := fmt.Sprintf("127.0.0.1:%d", port)
			if l, err := net.Listen("tcp", at); err == nil {
				l.Close()
				t.Cleanup(func() { lock.Close() })
				return at
			}
		}
		lock.Close()
	}
	t.Fatal("no free port")
	return ""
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
	w.T.Setenv("LYNK_PROGRAM", Program(w.T))
	w.reopen(name, nil)
	d := node.NewDaemon(w.Node[name])
	if hook != nil {
		hook(d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Serve(ctx) }()
	w.stop[name] = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			w.T.Errorf("%s: %v", name, err)
		}
	})
	w.T.Cleanup(w.stop[name])
	w.Wait("the daemon of "+name, func() bool {
		return d.JSON(context.Background(), name, "GET", "/look", nil, nil) == nil
	})
	return d
}

func (w *Net) Stop(name string) { w.stop[name]() }

// Wait fails the test when something does not come true within ten seconds.
func (w *Net) Wait(what string, ok func() bool) {
	w.T.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	w.T.Fatalf("waited too long for %s", what)
}

var build = sync.OnceValues(func() (string, error) {
	_, here, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(here), "..", "..")
	// One place for each checkout. Several test programs may build it at the same time, so it is put there in one step.
	dir := filepath.Join(os.TempDir(), fmt.Sprintf("lynk-test-%d-%x", os.Getuid(), sha256.Sum256([]byte(root)))[:30])
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(dir, "lynk")
	fresh := fmt.Sprintf("%s-%d", p, os.Getpid())
	defer os.Remove(fresh)
	cmd := exec.Command("go", "build", "-o", fresh, "./cmd/lynk")
	cmd.Dir, cmd.Stderr = root, os.Stderr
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
