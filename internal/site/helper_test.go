package site

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

// What all tests share is set here once, so that they can run side by side. A test that changes a package variable or the
// environment does not call t.Parallel: Go runs it alone.
func TestMain(m *testing.M) {
	helperPrefix = "lynk-test-"
	if image := os.Getenv("LYNK_TEST_DATA_IMAGE"); image != "" {
		volumeImage = image
	}
	if stage := os.Getenv("LYNK_TEST_RESTORE_STAGE"); stage != "" {
		fmt.Fprintln(os.Stderr, "worker returned:", restoreWorker(stage))
		os.Exit(1)
	}
	reportTrouble = func(context.Context, *node.Node, notify.Trouble) error { return nil }
	place = func(_ context.Context, _ *node.Node, need machine.Need) (machine.Choice, error) {
		on := need.Only
		if on == "" {
			on = "two"
		}
		return machine.Choice{Machine: on, Why: "room"}, nil
	}
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, e := os.MkdirTemp("", "lynk-site-test-")
	if e != nil {
		panic(e)
	}
	defer os.RemoveAll(dir)
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config")) // for Caddy
	os.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	if real, e := exec.LookPath("docker"); e == nil {
		delays = filepath.Join(dir, "delays")
		bin := filepath.Join(dir, "bin")
		script := fmt.Sprintf("#!/bin/sh\neval \"$(cat '%s'/* 2>/dev/null)\"\nexec '%s' \"$@\"\n", delays, real)
		if e := errors.Join(os.Mkdir(delays, 0700), os.Mkdir(bin, 0700), os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700)); e != nil {
			panic(e)
		}
		os.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	}
	return m.Run()
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func write(t *testing.T, name, text string) { t.Helper(); must(t, node.WriteFile(name, []byte(text))) }

// slow marks what runs before a release only: `go test -short` leaves it out.
func slow(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("runs before a release")
	}
}

func needImage(t *testing.T, image string) {
	t.Helper()
	if docker.Command(t.Context(), &node.Node{Home: t.TempDir()}, "image", "inspect", image).Run() != nil {
		t.Skip("needs the local image " + image)
	}
}
func testHelper(t *testing.T) { t.Helper(); needImage(t, volumeImage) }

var delays string

// delayDocker runs a shell command before each docker command that matches. Tests run side by side, so the match has to
// name a folder or site of this test.
func delayDocker(t *testing.T, match, do string) (off func()) {
	t.Helper()
	rule := filepath.Join(delays, rand.Text())
	next := filepath.Join(delays, "."+filepath.Base(rule))
	must(t, os.WriteFile(next, fmt.Appendf(nil, "case \"$*\" in *%s*) %s;; esac\n", match, do), 0600))
	must(t, os.Rename(next, rule))
	off = func() { _ = os.Remove(rule) }
	t.Cleanup(off)
	return off
}

// direct runs the scripts that work on these folders right here instead of in a container, which takes Docker many times as
// long. The files have to belong to the user of the test. LYNK_TEST_CONTAINERS=1 and a Mac use containers for all.
func direct(t *testing.T, dirs ...string) {
	t.Helper()
	if runtime.GOOS != "linux" || os.Getenv("LYNK_TEST_CONTAINERS") != "" {
		return
	}
	for _, dir := range dirs {
		delayDocker(t, "src="+dir+",dst=/work", `while test "$1" != -ec; do shift; done; shift; cd '`+dir+`' || exit 1; exec sh -ec "$@"`)
	}
}

type network struct {
	*testnet.Net
	t     *testing.T
	hosts map[string]*manager
	from  string // the machine on which the commands run
}

var setProgram sync.Once

// startProgram makes the program for the daemons here, once: testnet would change the environment of each test.
func startProgram(t *testing.T) {
	t.Helper()
	setProgram.Do(func() { os.Setenv("LYNK_PROGRAM", testnet.Program(t)) })
}

// setup starts "one", "two" and the machines that are named.
func setup(t *testing.T, more ...string) *network {
	t.Helper()
	startProgram(t)
	names := append([]string{"one", "two"}, more...)
	n := &network{testnet.New(t, names...), t, map[string]*manager{}, "one"}
	for _, name := range names {
		startHost(n, name)
	}
	return n
}
func startHost(nw *network, name string) {
	nw.Start(name, func(x *node.Daemon) {
		h := &manager{Daemon: x, told: Told{}}
		nw.hosts[name] = h
		x.Mux.HandleFunc("POST /site/do", h.handle)
		x.Mux.HandleFunc("/site/copy/{name}", h.copy)
	})
}

var openNode sync.Mutex

// main is one call of the program. LYNK_HOME matters until the command begins: from then on it has its node.
func (n *network) main(ctx context.Context, in io.Reader, out, errs io.Writer, args ...string) int {
	openNode.Lock()
	opened := sync.OnceFunc(openNode.Unlock)
	defer opened()
	os.Setenv("LYNK_HOME", n.Node[n.from].Home)
	list := Commands()
	for i := range list {
		run := list[i].Run
		list[i].Run = func(c *cli.Ctx) error { opened(); return run(c) }
	}
	return cli.Commands(list).Main(ctx, append([]string{"site"}, args...), in, out, errs)
}
func (n *network) call(ok bool, args ...string) string {
	n.t.Helper()
	var b bytes.Buffer
	code := n.main(n.t.Context(), strings.NewReader(""), &b, &b, args...)
	if (code == 0) != ok {
		n.t.Fatalf("unexpected exit %d for %s: %s", code, args[0], b.String())
	}
	return b.String()
}
func (n *network) try(args ...string) (string, bool) {
	n.t.Helper()
	var b bytes.Buffer
	code := n.main(n.t.Context(), strings.NewReader(""), &b, &b, args...)
	n.t.Logf("lynk site %s: exit %d  %s", strings.Join(args, " "), code, strings.TrimSpace(b.String()))
	return b.String(), code == 0
}
func (n *network) site() Site {
	n.t.Helper()
	f, e := n.Node["one"].Newest(n.t.Context())
	must(n.t, e)
	s, e := Get(f, "demo")
	must(n.t, e)
	return s
}

func publishFixture(t *testing.T, nw *network, to string) (dir, data string) {
	t.Helper()
	dir = t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "app")
	nw.call(true, "publish", "demo", dir, "--on", "two", "--to", to)
	data = nw.Node["two"].Data("sites", "demo", "data")
	write(t, filepath.Join(data, "photo"), "photo")
	return
}
func backupStore(nw *network, on string) string { return nw.Node[on].Data("site-backups", "demo") }

// empty removes the contents of folders in the end, through a container only when that takes another user.
func empty(t *testing.T, m *manager, dirs ...string) {
	x := &job{manager: m, name: "cleanup", dir: t.TempDir()}
	t.Cleanup(func() {
		for _, dir := range dirs {
			if !exists(dir) {
				continue
			}
			prepareDelete(dir)
			left := false
			files, _ := os.ReadDir(dir)
			for _, f := range files {
				left = os.RemoveAll(filepath.Join(dir, f.Name())) != nil || left
			}
			if left {
				_ = x.volume(context.Background(), dir, true, nil, nil, `find . -mindepth 1 -delete`)
			}
		}
	})
}

func stackFixture(t *testing.T, nw *network, hosts ...string) (*job, Site) {
	t.Helper()
	s := Site{Name: "demo", On: "two", Kind: "stack", Version: 1, Port: 8500, Inner: 80, Service: "web", Compose: "compose.yaml", Stopped: time.Now(), Backup: &Backup{To: "one", Keep: 7}}
	for i, h := range hosts {
		s.Data = append(s.Data, Folder{Host: h, Inside: fmt.Sprintf("/d%d", i)})
	}
	m := nw.hosts["two"]
	saveFixture(t, m, s)
	j := m.lock("demo")
	must(t, os.MkdirAll(j.dir, 0700))
	empty(t, m, hosts...)
	return j, s
}
func saveFixture(t *testing.T, m *manager, s Site) {
	t.Helper()
	_, e := m.Save(t.Context(), "test", "site", func(settings.Files) (map[string]string, error) {
		return map[string]string{"sites/demo.yaml": settings.Encode(s)}, nil
	})
	must(t, e)
	for range 500 {
		if v, e := Get(m.Settings(), "demo"); e == nil && settings.Encode(v) == settings.Encode(s) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("settings did not arrive")
}
func findCopies(dir, name string) (found []string) {
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
		if d != nil && d.Name() == name {
			found = append(found, p)
		}
		return nil
	})
	return
}

func restoreWorker(stage string) error {
	var s Site
	if e := json.Unmarshal([]byte(os.Getenv("LYNK_TEST_SPEC")), &s); e != nil {
		return e
	}
	n, e := node.Open()
	if e != nil {
		return e
	}
	m := manager{Daemon: node.NewDaemon(n), told: Told{}}
	return m.lock(s.Name).receiveData(context.Background(), s, os.Stdin, stage, false)
}

// The daemon dies while a busy Docker still holds its last command. That command comes through after the recovery.
func TestRecoveryLateHelper(t *testing.T) {
	slow(t)
	t.Parallel()
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	write(t, filepath.Join(host, "photo"), "backup")
	j, s := stackFixture(t, nw, host)
	_, e := j.backup(t.Context(), s)
	must(t, e)
	write(t, filepath.Join(host, "photo"), "current")
	res, e := j.Peer(t.Context(), "one", "GET", "/site/copy/demo", nil, nil)
	must(t, e)
	defer res.Body.Close()
	tmp, e := os.MkdirTemp(j.dir, ".restore-")
	must(t, e)
	spec, e := json.Marshal(s)
	must(t, e)
	dir := t.TempDir()
	held, recovered, done := filepath.Join(dir, "held"), filepath.Join(dir, "recovered"), filepath.Join(dir, "done")
	real, e := exec.LookPath("docker")
	must(t, e)
	off := delayDocker(t, "src="+host+",dst=/work*root.tmp", fmt.Sprintf(`touch %s; for i in $(seq 600); do test ! -e %s || break; sleep 0.1; done; %s "$@" >%[4]s.out 2>&1; echo $? > %[4]s.new; mv %[4]s.new %[4]s; exit 1`, held, recovered, real, done))
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "LYNK_TEST_SPEC="+string(spec), "LYNK_TEST_RESTORE_STAGE="+tmp, "LYNK_HOME="+j.Home)
	cmd.Stdin = res.Body
	must(t, cmd.Start())
	defer cmd.Process.Kill()
	for end := time.Now().Add(time.Minute); !exists(held); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no swap")
		}
	}
	off()
	must(t, cmd.Process.Kill())
	_ = cmd.Wait()
	j.unlock()
	j = nw.hosts["two"].lock("demo")
	defer j.unlock()
	if j.record().Helper == "" {
		t.Fatal("the journal does not name the helper")
	}
	must(t, j.undoRestore(t.Context(), s))
	write(t, recovered, "")
	for end := time.Now().Add(time.Minute); !exists(done); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the late command did not end")
		}
	}
	if code := strings.TrimSpace(string(fileBytes(done))); code != "125" {
		t.Errorf("Docker did not refuse the late command: exit %s %s", code, fileBytes(done+".out"))
	}
	if got := string(fileBytes(filepath.Join(host, "photo"))); got != "current" {
		t.Fatalf("the helper swapped after recovery had finished: photo is %q, exit %s, journal: %v, copies LYNK lists: %d", got, fileBytes(done), exists(j.path(journal)), len(j.st.Before))
	}
}
