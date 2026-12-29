package project

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/t3"
	"github.com/getlynk/lynk/internal/testnet"
)

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

func put(t *testing.T, root, file, s string) {
	t.Helper()
	must(t, node.WriteFile(filepath.Join(root, file), []byte(s)))
}

func read(t *testing.T, root, file string) string {
	t.Helper()
	b, e := os.ReadFile(filepath.Join(root, file))
	must(t, e)
	return string(b)
}

func gitOK(t *testing.T, root string, args ...string) string {
	t.Helper()
	s, e := git(t.Context(), root, args...)
	must(t, e)
	return s
}

func repo(t *testing.T) string {
	root := t.TempDir()
	gitOK(t, root, "init", "-q", "-b", "main")
	put(t, root, ".gitignore", ".env\n.env.local\n.secrets/\n")
	put(t, root, "tracked", "initial")
	gitOK(t, root, "add", ".")
	gitOK(t, root, "commit", "-qm", "start")
	return root
}

func TestCheckoutSync(t *testing.T) {
	ctx := t.Context()
	src := repo(t)
	n := &node.Node{Home: t.TempDir()}
	p := Project{Name: "shop", Repo: src}
	old := saveProject
	t.Cleanup(func() { saveProject = old })
	count := 0
	saveProject = func(ctx context.Context, n *node.Node, x t3.Project) error {
		count++
		if x.Dir != p.dir(n) || !x.AutoPull || x.Setup != setupCommand {
			t.Error("wrong registration")
		}
		return nil
	}
	_, e := syncOne(ctx, n, p, true)
	must(t, e)
	root := p.dir(n)
	if !missing(root) || count != 0 {
		t.Fatal("preview changed files")
	}
	_, e = syncOne(ctx, n, p, false)
	must(t, e)
	put(t, src, "tracked", "updated")
	gitOK(t, src, "commit", "-qam", "remote")
	put(t, root, "tracked", "edited")
	_, e = syncOne(ctx, n, p, false)
	must(t, e)
	if read(t, root, "tracked") != "edited" {
		t.Fatal("lost edits")
	}
	gitOK(t, root, "checkout", "--", "tracked")
	_, e = syncOne(ctx, n, p, false)
	must(t, e)
	if read(t, root, "tracked") != "updated" {
		t.Fatal("did not advance")
	}
	gitOK(t, root, "switch", "-c", "topic")
	put(t, root, "work", "local")
	gitOK(t, root, "add", "work")
	gitOK(t, root, "commit", "-qm", "local")
	gitOK(t, root, "switch", "main")
	if checkout(ctx, n, p).Ahead != 1 {
		t.Fatal("missed unpushed branch")
	}
	_, e = syncOne(ctx, n, p, false)
	must(t, e)
	if gitOK(t, root, "show", "topic:work") != "local" {
		t.Fatal("lost a commit")
	}
}

func TestReadyStamp(t *testing.T) {
	root := repo(t)
	n := &node.Node{Home: t.TempDir()}
	p := Project{Setup: []string{"echo ran >> runs"}}
	for _, fresh := range []bool{false, false, true} {
		must(t, install(t.Context(), n, p, root, fresh))
	}
	put(t, root, "pnpm-lock.yaml", "changed")
	must(t, install(t.Context(), n, p, root, false))
	if strings.Count(read(t, root, "runs"), "ran") != 3 {
		t.Fatal("setup should run on first use, fresh, and lock change")
	}
}

func TestEnvEdits(t *testing.T) {
	nested := repo(t)
	put(t, nested, "sub/.env", "DEMO=example")
	if !slices.Contains(envFiles(t.Context(), Project{}, nested, book{}), "sub/.env") {
		t.Fatal("missed nested env file")
	}
	s := "# header\r\nexport DEMO = 'one\ntwo'  # note\r\nB=hello#world\r\nDEMO=old\r\n"
	got, e := update(s, map[string]string{"DEMO": quote("new value"), "LAST": "ok"})
	must(t, e)
	if got != "# header\r\nexport DEMO = 'new value'  # note\r\nB=hello#world\r\nDEMO='new value'\r\nLAST=ok\r\n" {
		t.Fatal("lost formatting")
	}
	if _, e = update("BAD='unterminated", map[string]string{"X": "abc"}); e == nil {
		t.Fatal("ambiguous quotes accepted")
	}
	for _, k := range []string{"PATH", "BASH_ENV", "GIT_EDITOR", "NODE_OPTIONS", "HTTP_PROXY"} {
		if validItem(".env", k) {
			t.Error(k)
		}
	}
	root := repo(t)
	must(t, os.Symlink(t.TempDir(), filepath.Join(root, ".secrets")))
	if private(t.Context(), root, ".secrets/demo.key") || private(t.Context(), root, "tracked") {
		t.Fatal("unsafe file accepted")
	}
}

func TestVault(t *testing.T) {
	ctx := t.Context()
	w := testnet.New(t, "hub", "peer")
	id, e := age.GenerateX25519Identity()
	must(t, e)
	for _, n := range w.Node {
		i := n.Identity
		i.Vault = id.String()
		must(t, n.Become(i))
	}
	hub := w.Start("hub", registerVault)
	w.Start("peer", registerVault)
	peer := w.Node["peer"]
	other := repo(t)
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(other, ".git", "index"))
	initial := gitOK(t, other, "rev-parse", "HEAD")
	v := book{Project: "shop", Items: map[string]entry{".env\x00DEMO": {Raw: []byte("'synthetic sample'")}}}
	must(t, publishBook(ctx, peer, v, ""))
	for _, n := range w.Node {
		s, e := localVault(n.Data("vault"), "shop")
		must(t, e)
		if len(s.Data) == 0 || bytes.Contains(s.Data, []byte("synthetic")) {
			t.Fatal("not encrypted")
		}
		gitOK(t, n.Data("vault"), "show", "--stat", "HEAD")
		put(t, n.Data("vault"), "index.lock", "stale")
	}
	old, rev, away, e := fetchBook(ctx, peer, "shop")
	must(t, e)
	if away || old.Version != 1 {
		t.Fatal("peer not up to date")
	}
	must(t, hub.PauseWrites(ctx))
	e = publishBook(ctx, peer, old, rev)
	var fail *node.Failed
	if !errors.As(e, &fail) || fail.Status != 503 {
		t.Fatal("accepted a write while paused")
	}
	must(t, hub.ResumeWrites())
	restored := &node.Node{Home: t.TempDir(), Identity: hub.Identity}
	gitOK(t, restored.Home, "clone", hub.Data("vault"), restored.Data("vault"))
	copied, e := localVault(restored.Data("vault"), "shop")
	must(t, e)
	if copied.Rev != rev {
		t.Fatal("restored bundle lost its vault")
	}
	test := old
	test.Version++
	data, e := seal(restored, test)
	must(t, e)
	must(t, storeVault(ctx, restored, "shop", snapshot{rev, data}, true))
	updated, e := localVault(restored.Data("vault"), "shop")
	must(t, e)
	if updated.Rev == rev {
		t.Fatal("restored vault did not advance")
	}
	must(t, publishBook(ctx, hub.Node, old, rev))
	if gitOK(t, other, "rev-parse", "HEAD") != initial || gitOK(t, other, "status", "--porcelain") != "" {
		t.Fatal("changed the calling repository")
	}
	if s, e := localVault(peer.Data("vault"), "shop"); e != nil || s.Rev == rev {
		t.Fatal("did not immediately copy the encrypted change")
	}
	if e = publishBook(ctx, peer, old, rev); !errors.As(e, &fail) || fail.Status != 409 {
		t.Fatal("accepted a stale edit")
	}
	_, _, _, e = fetchBook(ctx, peer, "shop")
	must(t, e)
	w.Stop("hub")
	offline, _, away, e := fetchBook(ctx, peer, "shop")
	must(t, e)
	if !away || offline.Version != 2 {
		t.Fatal("offline copy missing")
	}
}

func TestDeliver(t *testing.T) {
	root := repo(t)
	n := &node.Node{Home: t.TempDir()}
	p := Project{Name: "shop"}
	busy := inUse
	defer func() { inUse = busy }()
	inUse = func(context.Context, string) bool { return true }
	v := book{Project: p.Name, Items: map[string]entry{".env\x00DEMO": {Raw: []byte("first")}, ".secrets/demo.key\x00": {Raw: []byte{1, 0, 2}}}}
	apply := func(force bool, take map[string]bool) EnvState {
		s, e := deliver(t.Context(), n, p, root, v, "", take, force, false)
		must(t, e)
		return s
	}
	if s := apply(false, nil); len(s.Waiting) != 0 || missing(filepath.Join(root, ".env")) {
		t.Fatal("waited for a new key")
	}
	apply(true, nil)
	if read(t, root, ".secrets/demo.key") != "\x01\x00\x02" {
		t.Fatal("binary file corrupted")
	}
	put(t, root, ".env", "DEMO=\n")
	if len(apply(false, nil).Differs) != 1 || read(t, root, ".env") != "DEMO=\n" {
		t.Fatal("overwrote empty value")
	}
	put(t, root, ".env", "DEMO=first\n")
	v.Items[".env\x00DEMO"] = entry{Raw: []byte("next")}
	if len(apply(false, nil).Waiting) != 1 {
		t.Fatal("overwrote a running key")
	}
	put(t, root, ".env", "DEMO=edited\n")
	v.Items[".env\x00DEMO"] = entry{Raw: []byte("second")}
	if s := apply(true, nil); len(s.Differs) != 1 || read(t, root, ".env") != "DEMO=edited\n" {
		t.Fatal("overwrote an edit")
	}
	apply(true, map[string]bool{".env\x00DEMO": true})
	if read(t, root, ".env") != "DEMO=second\n" {
		t.Fatal("take failed")
	}
	must(t, os.Remove(filepath.Join(root, ".env")))
	if len(apply(false, nil).Missing) != 0 || read(t, root, ".env") != "DEMO=second\n" {
		t.Fatal("did not recreate env")
	}
}

func TestEnvCLI(t *testing.T) {
	w := testnet.New(t, "hub")
	n := w.Node["hub"]
	id, e := age.GenerateX25519Identity()
	must(t, e)
	n.Vault = id.String()
	must(t, n.Become(n.Identity))
	d := w.Start("hub", registerVault)
	src := repo(t)
	p := Project{Name: "shop", Repo: src}
	root := p.dir(n)
	must(t, os.MkdirAll(filepath.Dir(root), 0700))
	gitOK(t, n.Home, "clone", src, root)
	_, e = d.Save(t.Context(), "hub", "add shop", func(settings.Files) (map[string]string, error) {
		return map[string]string{"projects/shop.yaml": settings.Encode(p)}, nil
	})
	must(t, e)
	t.Setenv("LYNK_HOME", n.Home)
	t.Chdir(root)
	call := func(code int, input string, args ...string) {
		var out bytes.Buffer
		got := cli.Commands(Commands()).Main(t.Context(), append([]string{"env", "--json"}, args...), strings.NewReader(input), &out, &out)
		if got != code || strings.Contains(out.String(), "synthetic") {
			t.Fatalf("unexpected exit %d for %v or leaked value", got, args)
		}
	}
	for _, s := range []string{"a'$b", "a'\"b", "a'\\b"} {
		call(1, s, "set", "BAD")
	}
	call(0, "synthetic example", "set", "DEMO")
	call(0, "", "list")
	work := filepath.Join(t.TempDir(), "work")
	gitOK(t, root, "worktree", "add", "--detach", work)
	t.Chdir(work)
	if got := cli.Commands(Commands()).Main(t.Context(), []string{"project", "ready"}, nil, io.Discard, io.Discard); got != 0 {
		t.Fatal("worktree setup failed", got)
	}
	if read(t, work, ".env") != read(t, root, ".env") {
		t.Fatal("worktree did not receive shared keys")
	}
	put(t, work, ".env", "DEMO=local-change\n")
	t.Chdir(root)
	call(0, "synthetic replacement", "set", "DEMO")
	t.Chdir(work)
	call(1, "", "share", "DEMO")
	call(0, "", "take", "DEMO")
	t.Chdir(root)
	call(0, "", "rm", "DEMO")
	call(0, "", "keep", "DEMO")
	call(1, "", "share", "DEMO")
	put(t, root, ".env.local", "SAMPLE=change-me\n")
	call(1, "", "share", "SAMPLE", "--file", ".env.local")
	p.Repo = repo(t)
	_, e = d.Save(t.Context(), "hub", "change repo", func(settings.Files) (map[string]string, error) {
		return map[string]string{"projects/shop.yaml": settings.Encode(p)}, nil
	})
	must(t, e)
	if _, _, _, e = fetchBook(t.Context(), d.Node, "shop"); e == nil {
		t.Fatal("vault followed project name")
	}
}

func TestDumpSafety(t *testing.T) {
	if checkDB(&Database{Key: "DB", Source: "DB"}) == nil || checkDB(&Database{Key: "DB", Also: map[string]string{"DB": "postgres://elsewhere"}}) == nil {
		t.Fatal("unsafe target accepted")
	}
	g := &postgres{p: Project{Database: &Database{Key: "DB", Also: map[string]string{"LOCAL": "http://localhost:{port1}"}}}, n: &node.Node{}, port: "4567", dbState: dbState{Owner: "ownership"}}
	if g.vars(record{Copy: Copy{Name: "lynk_tree_1"}, Ports: []int{1234, 1235}})["LOCAL"] != "http://localhost:1235" {
		t.Fatal("port mapping failed")
	}
	if _, e := g.oid("production"); e == nil {
		t.Fatal("accepted an external name")
	}
	if _, e := pgEnv("postgres://user@host/db?options=-c"); e != nil {
		t.Fatal(e)
	}
	r := &checkedDump{io.NopCloser(strings.NewReader("sample")), http.Header{}}
	if _, e := io.ReadAll(r); !errors.Is(e, errDump) {
		t.Fatal("accepted incomplete dump")
	}
}

func TestProductionCommand(t *testing.T) {
	root := repo(t)
	n := &node.Node{Home: t.TempDir()}
	p := Project{Name: "example", Database: &Database{Key: "LOCAL_DB", Source: "SOURCE_DB", Without: []string{"public.events"}}}
	put(t, root, ".env", "SOURCE_DB=postgresql://reader:synthetic@example.invalid/sample\n")
	old := dockerCmd
	defer func() { dockerCmd = old }()
	dockerCmd = func(ctx context.Context, n *node.Node, args ...string) *exec.Cmd {
		if strings.Contains(strings.Join(args, " "), "synthetic") || !slices.Contains(args, "--exclude-table-data=public.events") || !slices.Contains(args, "pg_dump") || !slices.Contains(args, "--log-driver=none") {
			t.Error("unsafe dump arguments")
		}
		return exec.CommandContext(ctx, "sh", "-c", `test "$PGOPTIONS" = "-c default_transaction_read_only=on" && test "$PGDATABASE" = sample`)
	}
	must(t, production(t.Context(), n, p, root, io.Discard))
}

func TestServerSnapshot(t *testing.T) {
	root := repo(t)
	put(t, root, "tracked", "edited")
	put(t, root, "new", "untracked")
	must(t, os.Mkdir(filepath.Join(root, "sub"), 0700))
	must(t, os.Symlink("../tracked", filepath.Join(root, "sub", "link")))
	put(t, root, ".env", "DEMO=synthetic\n")
	var b bytes.Buffer
	s := instance{Server: Server{Kind: "dev", Dir: root}, Args: []string{"node", "server.js", "--token", "synthetic"}}
	if strings.Contains(display(s.Args), "synthetic") {
		t.Fatal("credential in command")
	}
	s.Args = s.Args[:2]
	must(t, snapshotTree(t.Context(), root, s, &b))
	r := tar.NewReader(&b)
	_, e := r.Next()
	must(t, e)
	dir := t.TempDir()
	must(t, unpackTree(r, dir))
	if read(t, dir, "sub/link") != "edited" {
		t.Fatal("lost symlink")
	}
	if safeLink("link", "../escape") || safeLink("link", "/tmp") {
		t.Fatal("unsafe symlink")
	}
	if read(t, dir, "tracked") != "edited" || read(t, dir, "new") != "untracked" || !missing(filepath.Join(dir, ".env")) {
		t.Fatal("wrong snapshot")
	}
	n := &node.Node{Home: t.TempDir()}
	s.Name = "lynk-gateway"
	s.capabilities(n, false)
	if len(s.Can) > 0 {
		t.Fatal("can stop LYNK")
	}
	s.At = time.Now().Add(-15 * 24 * time.Hour)
	must(t, node.WriteJSON(n.State("servers.json"), []instance{s}))
	if list, e := history(n); e != nil || len(list) != 0 {
		t.Fatal("stale restart")
	}
	s.Args = []string{"node", "--token", "synthetic"}
	b2, _ := json.Marshal(public([]instance{s}, nil))
	if bytes.Contains(b2, []byte("synthetic")) {
		t.Fatal("raw args in look")
	}
}

func TestExpiryRequiresRemoval(t *testing.T) {
	main := repo(t)
	work := filepath.Join(t.TempDir(), "work")
	gitOK(t, main, "worktree", "add", "--detach", work)
	g := postgres{ctx: t.Context(), n: &node.Node{Home: filepath.Dir(main)}, p: Project{Dir: filepath.Base(main)}}
	r := record{Copy: Copy{Name: "lynk_tree_demo", For: work}}
	must(t, os.Rename(work, work+".hidden"))
	if g.expired(r) {
		t.Fatal("unreachable checkout expired")
	}
	must(t, os.Rename(work+".hidden", work))
	gitOK(t, main, "worktree", "remove", work)
	if !g.expired(r) {
		t.Fatal("removed checkout kept")
	}
	r.Name = base
	r.Until = time.Now().Add(-time.Hour)
	if g.expired(r) {
		t.Fatal("template expired")
	}
}

func TestLogFilter(t *testing.T) {
	n := &node.Node{Home: t.TempDir()}
	var out bytes.Buffer
	c := &cli.Ctx{Context: t.Context(), Node: n, Dir: n.Home, In: strings.NewReader("started\nAuthorization: synthetic\nDEMO=synthetic\n"), Out: &out}
	must(t, filterLogs(c))
	if out.String() != "started\n[hidden]\n[hidden]\n" {
		t.Fatal("log filter did not protect values")
	}
}

func TestNativeBuild(t *testing.T) {
	root := repo(t)
	n := &node.Node{Home: t.TempDir()}
	c := &cli.Ctx{Context: t.Context(), Node: n, Dir: root, Out: io.Discard}
	must(t, buildApp(c, root, App{ID: "example.app", Scheme: "sample", Build: `test "$APP_ID" = example.app && test "$APP_SCHEME" = sample && test "$CHECKOUT" = "$PWD"`}))
}

func TestWatchedService(t *testing.T) {
	n := &node.Node{Home: t.TempDir()}
	must(t, n.Become(node.Identity{Name: "one"}))
	m := settings.Machine{Watch: map[string]settings.Watch{"important": {Services: []string{"billing-*"}, Protected: true}}}
	must(t, node.WriteJSON(n.Data("settings.json"), settings.Files{Data: map[string]string{"machines/one.yaml": settings.Encode(m)}}))
	n, e := node.OpenAt(n.Home)
	must(t, e)
	s := instance{ID: "billing-worker.service", Server: Server{Name: "billing-worker", Kind: "service"}}
	s.capabilities(n, false)
	if len(s.Can) != 0 || s.Note != "protected" {
		t.Fatal("watched service is stoppable")
	}
}

// A child of TestReceive listens only on an ephemeral loopback port. Its
// deadline keeps it from outliving a failed assertion.
func TestListenerChild(t *testing.T) {
	at := os.Getenv("LYNK_TEST_LISTENER")
	if at == "" {
		return
	}
	if read(t, ".", "tracked") != "edited" || read(t, ".", "new") != "untracked" {
		t.Fatal("wrong checkout")
	}
	l, e := net.Listen("tcp4", at)
	must(t, e)
	defer l.Close()
	l.(*net.TCPListener).SetDeadline(time.Now().Add(12 * time.Second))
	fmt.Println("server started")
	fmt.Println("TOKEN=synthetic")
	for {
		c, e := l.Accept()
		if e != nil {
			return
		}
		c.SetDeadline(time.Now().Add(time.Second))
		var b [1]byte
		_, e = c.Read(b[:])
		c.Close()
		if e == nil && b[0] == 1 {
			return
		}
	}
}
func TestReceive(t *testing.T) {
	t.Setenv("INVOCATION_ID", "")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	w := testnet.New(t, "hub")
	d := w.Start("hub", registerVault)
	src := repo(t)
	p := Project{Name: "shop", Repo: src, Services: []Service{{Name: "attention", Env: "MISSING"}}}
	_, e := d.Save(ctx, "hub", "shop", func(settings.Files) (map[string]string, error) {
		return map[string]string{"projects/shop.yaml": settings.Encode(p)}, nil
	})
	must(t, e)
	put(t, src, "tracked", "edited")
	put(t, src, "new", "untracked")
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	must(t, e)
	port := l.Addr().(*net.TCPAddr).Port
	at := l.Addr().String()
	l.Close()
	bin, e := os.Executable()
	must(t, e)
	s := instance{Server: Server{Name: "shop-dev", Project: "shop", Kind: "dev", Dir: src, Ports: []int{0, port}}, Args: []string{"sh", "-c", `exec "$LYNK_TEST_BIN" -test.run=^TestListenerChild$`}, Env: []string{"LYNK_TEST_LISTENER=" + at, "LYNK_TEST_BIN=" + bin}}
	var b bytes.Buffer
	must(t, snapshotTree(ctx, src, s, &b))
	broken := bytes.Clone(b.Bytes()[:1030])
	if receive(ctx, d.Node, bytes.NewReader(broken)) == nil {
		t.Fatal("accepted broken tree")
	}
	if left, _ := os.ReadDir(filepath.Join(d.Home, "code", "moved")); len(left) > 0 {
		t.Fatal("left a failed move")
	}
	must(t, receive(ctx, d.Node, &b))
	c, e := net.DialTimeout("tcp4", at, time.Second)
	must(t, e)
	_, e = c.Write([]byte{1})
	c.Close()
	must(t, e)
	w.Wait("the test server to exit", func() bool { return !answers(port) })
	files, _ := filepath.Glob(d.State("logs", "*.log"))
	if len(files) != 1 {
		t.Fatal("no server log")
	}
	w.Wait("the filtered startup log", func() bool {
		data, _ := os.ReadFile(files[0])
		return bytes.Contains(data, []byte("server started")) && bytes.Contains(data, []byte("[hidden]")) && !bytes.Contains(data, []byte("synthetic"))
	})
}

func TestAddSyncsSelectedMachines(t *testing.T) {
	w := testnet.New(t, "hub", "two", "skip")
	d := w.Start("hub", Start)
	peer := w.Start("two", Start)
	w.Start("skip", Start)
	t.Setenv("LYNK_HOME", d.Home)
	old := saveProject
	t.Cleanup(func() { saveProject = old })
	saveProject = func(context.Context, *node.Node, t3.Project) error { return nil }
	src := repo(t)
	var out bytes.Buffer
	call := func(input string, args ...string) {
		t.Helper()
		if code := cli.Commands(Commands()).Main(t.Context(), append([]string{"project"}, args...), strings.NewReader(input), &out, &out); code != 0 {
			t.Fatalf("project %s failed (%d): %s", args[0], code, out.String())
		}
	}
	call("", "add", src, "--name", "shop", "--not-on", "skip")
	if !strings.Contains(out.String(), "Starting project sync") {
		t.Error("sync not announced")
	}
	p := Project{Name: "shop"}
	for _, m := range []string{"hub", "two", "skip"} {
		if missing(filepath.Join(p.dir(w.Node[m]), "tracked")) != (m == "skip") {
			t.Errorf("wrong checkout on %s", m)
		}
	}
	for _, verb := range []string{"add", "sync"} {
		if verb == "sync" {
			call("", "sync")
		}
		for _, machine := range []*node.Daemon{d, peer} {
			var projects Projects
			machine.Looks()[machine.Name].Part("projects", &projects)
			if co := projects["shop"]; co.Dir != p.dir(machine.Node) || co.Problem != "" {
				t.Errorf("%s did not report the checkout during %s: %+v", machine.Name, verb, co)
			}
			must(t, machine.Tell("projects", Projects{}))
		}
	}
	data, _ := json.Marshal(Project{Repo: src, Ports: map[int]string{3000: "web"}})
	call(string(data), "set", "shop", "--file", "-")
	got, e := Get(d.Settings(), "shop")
	must(t, e)
	if got.Ports[3000] != "web" {
		t.Error("lost ports")
	}
}

func TestDatabaseKeyInAnotherFile(t *testing.T) {
	p := Project{Database: &Database{File: "api/.env", Key: "DATABASE_URL", Also: map[string]string{"API_URL": "x"}}}
	for _, c := range []struct {
		file, key string
		own       bool
	}{{"api/.env", "API_URL", true}, {"", "API_URL", true}, {"app/.env", "API_URL", false}, {"app/.env", "DATABASE_URL", true}, {"api/.env", "OTHER", false}} {
		if dbKey(p, c.file, c.key) != c.own {
			t.Error(c)
		}
	}
}
