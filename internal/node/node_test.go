package node_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/hook"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

// Set the shared program before parallel tests resume so Net.Start never needs t.Setenv.
func parallelNetwork(t *testing.T) {
	t.Helper()
	if err := os.Setenv("LYNK_PROGRAM", testnet.Program(t)); err != nil {
		t.Fatal(err)
	}
	t.Parallel()
}

func TestSettingsReachEveryMachine(t *testing.T) {
	parallelNetwork(t)
	w := testnet.New(t, "one", "two", "three")
	one, two := w.Start("one", nil), w.Start("two", nil)
	rename := func(to string) func(settings.Files) (map[string]string, error) {
		return func(f settings.Files) (map[string]string, error) {
			n := f.Network()
			n.Name = to
			return map[string]string{"network.yaml": settings.Encode(n)}, nil
		}
	}
	if _, err := two.Save(t.Context(), "", "a better name", rename("home")); err != nil {
		t.Fatal(err)
	}
	for _, d := range []*node.Daemon{one, two} {
		w.Wait("the new name", func() bool { return d.Settings().Network().Name == "home" })
	}
	// A machine that was off gets it when it is back, and one that starts without the hub works from its copy.
	three := w.Start("three", nil)
	w.Wait("the new name", func() bool { return three.Settings().Network().Name == "home" })
	w.Stop("three")
	w.Stop("one")
	three = w.Start("three", nil)
	if three.Settings().Network().Name != "home" {
		t.Fatal("the copy is lost")
	}
	if _, err := three.Save(t.Context(), "", "x", rename("other")); !errors.Is(err, node.ErrAway) {
		t.Fatal(err)
	}
}

func TestSaveAtTheSameTime(t *testing.T) {
	parallelNetwork(t)
	w := testnet.New(t, "one", "two")
	w.Start("one", nil)
	two := w.Start("two", nil)
	now, err := two.Newest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	about := func(text string) settings.Change {
		m, _ := now.Machine("two")
		m.About = text
		return settings.Change{Base: now.Rev, Files: map[string]string{"machines/two.yaml": settings.Encode(m)}, By: "test", Why: text}
	}
	if _, err := two.SaveFrom(t.Context(), about("first")); err != nil {
		t.Fatal(err)
	}
	_, err = two.SaveFrom(t.Context(), about("second"))
	var conflict *settings.Conflict
	if !errors.As(err, &conflict) || !strings.Contains(conflict.Diff, "first") {
		t.Fatal(err)
	}
}

func TestOnlyOurMachines(t *testing.T) {
	parallelNetwork(t)
	w := testnet.New(t, "one", "two")
	one := w.Start("one", func(d *node.Daemon) {
		d.Own("POST", "/hook/deliver", hook.Token(d.Key), func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(202) })
	})
	for _, test := range []struct {
		method, path, key string
		want              int
	}{
		{"POST", "/hook/deliver", hook.Token(one.Key), 202},
		{"POST", "/hook/deliver", one.Key, 401},
		{"GET", "/hook/deliver", hook.Token(one.Key), 401},
		{"POST", "/hook%2Fdeliver", hook.Token(one.Key), 401},
		{"GET", "/look", hook.Token(one.Key), 401},
		{"GET", "/settings", hook.Token(one.Key), 401},
		{"POST", "/run", hook.Token(one.Key), 401},
		{"POST", "/hook/send", hook.Token(one.Key), 401},
	} {
		r, err := http.NewRequest(test.method, "http://"+one.Me().Address+test.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+test.key)
		answer, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		answer.Body.Close()
		if answer.StatusCode != test.want {
			t.Fatalf("%s %s: %d, want %d", test.method, test.path, answer.StatusCode, test.want)
		}
	}
	for _, path := range []string{"/settings", "/look", "/looks", "/run", "/nothing"} {
		answer, err := http.Get("http://" + one.Me().Address + path)
		if err != nil || answer.StatusCode != http.StatusUnauthorized {
			t.Fatal(path, answer, err)
		}
	}
	stranger := &node.Node{Home: t.TempDir(), Identity: node.Identity{Name: "x", Hub: one.Me().Address, Key: "lynk_wrong"}}
	_, err := stranger.Newest(t.Context())
	var failed *node.Failed
	if !errors.As(err, &failed) || failed.Status != 401 {
		t.Fatal(err)
	}
	b, _ := json.Marshal(one.Settings())
	if strings.Contains(string(b), one.Key) {
		t.Fatal("the key is in the settings")
	}
	if s, err := os.Stat(one.Config("node.json")); err != nil || s.Mode().Perm() != 0o600 {
		t.Fatal(s.Mode(), err)
	}
}

func TestOwnScripts(t *testing.T) {
	parallelNetwork(t)
	w := testnet.New(t, "one", "two")
	one, two := w.Start("one", nil), w.Start("two", nil)
	save := func(text string) {
		if _, err := one.Save(t.Context(), "", "", func(settings.Files) (map[string]string, error) {
			return map[string]string{"bin/hello": text, "projects/shop.sql": text}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	at := two.Data("own", "bin", "hello")
	save("#!/bin/sh\necho hello\n")
	w.Wait("the script", func() bool {
		out, err := exec.Command(at).Output()
		return err == nil && string(out) == "hello\n"
	})
	save("")
	w.Wait("the script to go", func() bool {
		_, a := os.Stat(at)
		_, b := os.Stat(two.Data("own", "projects", "shop.sql"))
		return os.IsNotExist(a) && os.IsNotExist(b)
	})
}

func TestPauseWrites(t *testing.T) {
	parallelNetwork(t)
	w := testnet.New(t, "one", "two")
	one, two := w.Start("one", nil), w.Start("two", nil)
	save := func(name string) error {
		_, err := two.Save(t.Context(), "", "", func(f settings.Files) (map[string]string, error) {
			n := f.Network()
			n.Name = name
			return map[string]string{"network.yaml": settings.Encode(n)}, nil
		})
		return err
	}
	// A change that runs is waited for. When that takes too long, changes go on.
	end, err := one.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if err := one.PauseWrites(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if err := save("still-works"); err != nil {
		t.Fatal(err)
	}
	paused := make(chan error, 1)
	go func() { paused <- one.PauseWrites(t.Context()) }()
	w.Wait("the gate to close", func() bool { return save("x") != nil })
	select {
	case <-paused:
		t.Fatal("it did not wait for the change that runs")
	default:
	}
	end()
	if err := <-paused; err != nil {
		t.Fatal(err)
	}
	// A restart must not open it: the new hub may work already.
	w.Stop("one")
	one = w.Start("one", nil)
	if err := save("x"); err == nil || !strings.Contains(err.Error(), "moving") || node.Explain(err) == nil || node.Explain(err).Code != "hub_paused" || !node.Explain(err).Later {
		t.Fatal(err)
	}
	if err := errors.Join(one.ResumeWrites(), save("again")); err != nil {
		t.Fatal(err)
	}
}

func TestStopThere(t *testing.T) {
	if testing.Short() {
		t.Skip("runs before a release")
	}
	w := testnet.New(t, "one", "two")
	one, two := w.Start("one", nil), w.Start("two", nil)
	script := two.Home + "/program"
	// The parent exits on TERM. Its silent child ignores TERM and must be
	// killed with the process group, even after the parent closes its pipes.
	const program = `#!/bin/sh
if [ "$1" = left ]; then sleep 0.2 & exit 0; fi
trap 'exit 0' TERM
sh -c 'trap "" TERM; echo $$ >pid; exec sleep 30' </dev/null >/dev/null 2>&1 &
wait
`
	if err := os.WriteFile(script, []byte(program), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LYNK_PROGRAM", script)
	// It says nothing, does not listen to the signal, and our input stays open, as a terminal does.
	in, open, _ := os.Pipe()
	defer in.Close()
	defer open.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := one.Run(ctx, "two", node.Call{Argv: []string{"wait"}}, in, io.Discard, io.Discard)
		done <- err
	}()
	var pid string
	w.Wait("silent child", func() bool {
		b, _ := os.ReadFile(two.Home + "/pid")
		pid = strings.TrimSpace(string(b))
		return pid != "" && exec.Command("kill", "-0", pid).Run() == nil
	})
	start := time.Now()
	cancel()
	if err := <-done; err == nil || time.Since(start) > 5*time.Second {
		t.Fatal(err, time.Since(start))
	}
	// What a command leaves in the background is no failure.
	if code, err := one.Run(t.Context(), "two", node.Call{Argv: []string{"left"}}, nil, io.Discard, io.Discard); code != 0 || err != nil {
		t.Fatal(code, err)
	}

	w.Wait("the end of what ignored the signal", func() bool {
		return exec.Command("kill", "-0", pid).Run() != nil
	})
}

func TestSettingsAfterAFullDisk(t *testing.T) {
	parallelNetwork(t)
	w := testnet.New(t, "one", "two")
	one := w.Start("one", nil)
	var told atomic.Int32
	two := w.Start("two", func(d *node.Daemon) { d.OnChange(func(_, _ settings.Files) { told.Add(1) }) })
	was := two.Settings().Rev
	if err := os.Chmod(two.Data(), 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(two.Data(), 0o700)
	next, err := one.Save(t.Context(), "", "", func(settings.Files) (map[string]string, error) {
		return map[string]string{"bin/hello": "#!/bin/sh\n"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if two.Settings().Rev != was || told.Load() != 1 {
		t.Fatal("it works with settings that are not on its disk")
	}
	if err := os.Chmod(two.Data(), 0o700); err != nil {
		t.Fatal(err)
	}
	w.Wait("the settings on two", func() bool { return two.Settings().Rev == next.Rev && told.Load() == 2 })
	if again, err := node.OpenAt(two.Home); err != nil || again.Settings().Rev != next.Rev {
		t.Fatal(err)
	}
}

func TestNoAccidents(t *testing.T) {
	parallelNetwork(t)
	w := testnet.New(t, "one", "two")
	one, two := w.Start("one", nil), w.Start("two", nil)
	_, err := two.Save(t.Context(), "", "", func(f settings.Files) (map[string]string, error) {
		n := f.Network()
		n.Hub = "two"
		return map[string]string{"network.yaml": settings.Encode(n)}, nil
	})
	if err == nil || !strings.Contains(err.Error(), "lynk admin hub") || one.Settings().Network().Hub != "one" {
		t.Fatal(err)
	}
	w.Stop("one")
	if _, err := one.Save(t.Context(), "", "", func(settings.Files) (map[string]string, error) {
		return map[string]string{"bin/x": "x"}, nil
	}); err == nil || !strings.Contains(err.Error(), "not running on this machine") {
		t.Fatal(err)
	}
}

func TestUnlockWithInheritedDescriptor(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "lock")
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		t.Fatal(err)
	}
	child, err := syscall.Dup(int(f.Fd()))
	if err != nil {
		f.Close()
		t.Fatal(err)
	}
	defer syscall.Close(child)
	node.Unlock(f)

	next, err := os.OpenFile(f.Name(), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if err := syscall.Flock(int(next.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal("child still holds the lock:", err)
	}
}
