package project

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/t3"
)

func checkoutFixture(t *testing.T, p Project) (*node.Node, string) {
	n := &node.Node{Home: t.TempDir()}
	must(t, n.Become(node.Identity{Name: "one"}))
	must(t, node.WriteJSON(n.Data("settings.json"), settings.Files{Data: map[string]string{"network.yaml": "hub: one\n", "projects/" + p.Name + ".yaml": settings.Encode(p)}}))
	n, e := node.OpenAt(n.Home)
	must(t, e)
	root := p.dir(n)
	must(t, os.MkdirAll(filepath.Dir(root), 0700))
	gitOK(t, n.Home, "clone", p.Repo, root)
	t.Setenv("LYNK_HOME", n.Home)
	t.Chdir(root)
	return n, root
}
func runReady(t *testing.T, want int) string {
	var out bytes.Buffer
	code := cli.Commands(Commands()).Main(t.Context(), []string{"project", "ready", "--fresh"}, nil, &out, &out)
	if code != want {
		t.Fatalf("ready exit %d, want %d", code, want)
	}
	return out.String()
}
func TestLiveMainAndManualPull(t *testing.T) {
	p := Project{Name: "shop", Repo: repo(t), Live: true, Setup: []string{"touch ran"}}
	n, root := checkoutFixture(t, p)
	put(t, root, ".env", "DEMO=private\n")
	if !strings.Contains(runReady(t, 0), "Live services") || !missing(filepath.Join(root, "ran")) {
		t.Fatal("live main ran setup")
	}
	put(t, p.Repo, "tracked", "later")
	gitOK(t, p.Repo, "commit", "-qam", "later")
	old := saveProject
	defer func() { saveProject = old }()
	saveProject = func(ctx context.Context, n *node.Node, x t3.Project) error {
		if x.AutoPull || !strings.Contains(x.Setup, "[ $? -eq 3 ]") {
			t.Error("unsafe T3 defaults")
		}
		return nil
	}
	manual := false
	for _, cfg := range []Project{p, {Name: p.Name, Repo: p.Repo, Pull: &manual}} {
		_, e := syncOne(t.Context(), n, cfg, false)
		must(t, e)
		if read(t, root, "tracked") != "initial" || !missing(filepath.Join(root, ".git/FETCH_HEAD")) {
			t.Fatal("pulled into a manual checkout")
		}
	}
	work := filepath.Join(t.TempDir(), "work")
	gitOK(t, root, "worktree", "add", "--detach", work)
	t.Chdir(work)
	runReady(t, 0)
	if missing(filepath.Join(work, "ran")) || !missing(filepath.Join(work, ".env")) {
		t.Fatal("worktree did not run independently")
	}
}
func TestServiceChecks(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ready" {
			w.WriteHeader(500)
		}
	}))
	defer s.Close()
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	must(t, e)
	defer l.Close()
	go func() {
		c, e := l.Accept()
		if e != nil {
			return
		}
		defer c.Close()
		var b [8]byte
		if _, e = io.ReadFull(c, b[:]); e == nil && b[7] == 47 {
			c.Write([]byte("N"))
		}
	}()
	if !serviceUp(t.Context(), l.Addr().String(), "postgres") {
		t.Fatal("Postgres probe failed")
	}
	port := s.Listener.Addr().(*net.TCPAddr).Port
	p := Project{Name: "shop", Repo: repo(t), Setup: []string{"touch ran"}, Ports: map[int]string{port: "API"}, Services: []Service{{Name: "healthy", Env: "ENDPOINT", Check: "/ready"}, {Name: "missing", Port: port, Check: "/wrong", Start: "run example"}, {Name: "other", Env: "REMOTE"}}}
	_, root := checkoutFixture(t, p)
	put(t, root, ".env", "ENDPOINT="+s.URL+"\nREMOTE=https://example.invalid/\n")
	out := runReady(t, 3)
	if !strings.Contains(out, "healthy is up") || !strings.Contains(out, "run example") || !strings.Contains(out, "Another copy") || strings.Contains(out, "example.invalid") || missing(filepath.Join(root, "ran")) {
		t.Fatal("incorrect service report")
	}
}
func TestReadyKeepsGoing(t *testing.T) {
	p := Project{Name: "shop", Repo: repo(t), Setup: []string{"touch ran"}, Database: &Database{Key: "LOCAL_DB"}}
	n, root := checkoutFixture(t, p)
	put(t, n.Data("vault"), "shop.age", "bad vault")
	old := readyDocker
	defer func() { readyDocker = old }()
	readyDocker = func(context.Context, *node.Node) error { return errDocker }
	out := runReady(t, 3)
	if missing(filepath.Join(root, "ran")) || !strings.Contains(out, "Keys:") || strings.Contains(out, "Database:") {
		t.Fatal("lost a readiness check")
	}
}

func TestCommandDiagnostics(t *testing.T) {
	p := Project{Name: "shop", Repo: repo(t), Setup: []string{`echo first; i=0; while [ "$i" -lt 25 ]; do echo step; i=$((i+1)); done; cat .env; echo "Bearer example-credential" >&2; echo 'missing compiler' >&2; exit 1`}}
	n, root := checkoutFixture(t, p)
	put(t, root, ".env", "DEMO=synthetic-value\n")
	var log bytes.Buffer
	c := &cli.Ctx{Context: t.Context(), Node: n, Log: &log, Dir: root}
	e := install(c, n, p, root, true)
	if e == nil || !strings.Contains(e.Error(), "missing compiler") || strings.Contains(e.Error(), "first") || !strings.Contains(log.String(), "first") || len(strings.Split(e.Error(), "\n")) != 21 {
		t.Fatal("missing installer output or incorrect tail")
	}
	if strings.Contains(log.String()+e.Error(), "synthetic-value") || strings.Contains(log.String()+e.Error(), "example-credential") {
		t.Fatal("unsafe installer output")
	}
	r := diagnostics(c, p, root)
	_, _ = r.Write([]byte("failure synthetic-"))
	_, _ = r.Write([]byte("value\n"))
	if strings.Contains(log.String(), "synthetic-value") {
		t.Fatal("leak across writes")
	}
	if out := runReady(t, 1); !strings.Contains(out, "missing compiler") {
		t.Fatal("setup error lost")
	}
	_, e = git(t.Context(), root, "show", "synthetic-value")
	if e == nil || !strings.Contains(e.Error(), "fatal:") || strings.Contains(e.Error(), "synthetic-value") {
		t.Fatal("unsafe or missing Git error")
	}
}
func TestDatabaseNames(t *testing.T) {
	if checkDB(&Database{Key: "DB", Without: []string{"pgboss.job*"}}) != nil || checkDB(&Database{Key: "DB", Without: []string{"job*wrong"}}) == nil {
		t.Fatal("bad table patterns")
	}
	if copyLabel(Copy{Name: "lynk_named_demo_work"}) != "demo-work" || copyLabel(Copy{Name: "lynk_tree_1", For: "/checkout"}) != "/checkout" || copySize(1234567) != "1.2 MB" {
		t.Fatal("unreadable database listing")
	}
}

func TestDockerAndDumpErrors(t *testing.T) {
	p := Project{Name: "shop", Repo: repo(t), Database: &Database{Key: "LOCAL", Dump: "cat .env >&2; echo 'dump program failed' >&2; exit 1"}}
	n, root := checkoutFixture(t, p)
	put(t, root, ".env", "DEMO=synthetic-value\n")
	e := production(t.Context(), n, p, root, io.Discard)
	if e == nil || !strings.Contains(e.Error(), "dump program failed") || strings.Contains(e.Error(), "synthetic-value") {
		t.Fatal("missing or unsafe dump diagnostics")
	}
	g, e := database(t.Context(), n, p)
	must(t, e)
	old := dockerCmd
	defer func() { dockerCmd = old }()
	dockerCmd = func(ctx context.Context, n *node.Node, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", "echo 'image unavailable synthetic-value' >&2; exit 1")
	}
	_, e = g.run(nil, nil, "inspect", "demo")
	if e == nil || !strings.Contains(e.Error(), "image unavailable") || strings.Contains(e.Error(), "synthetic-value") {
		t.Fatal("missing or unsafe Docker diagnostics")
	}
}

func TestLiveWrites(t *testing.T) {
	p := Project{Name: "demo", Live: true, Repo: repo(t), Database: &Database{Key: "LOCAL"}}
	n, root := checkoutFixture(t, p)
	c := &cli.Ctx{Context: t.Context(), Node: n, Dir: root}
	for _, verb := range []string{"share", "set", "take", "pull"} {
		if envCommand(verb)(c) != errLive {
			t.Error(verb)
		}
	}
	if err := dbCommand("refresh")(c); err == errLive || err == nil {
		t.Fatal("refresh must reach source selection without writing to the checkout")
	}
	for _, verb := range []string{"start", "add", "reset", "rm"} {
		if dbCommand(verb)(c) != errLive {
			t.Error(verb)
		}
	}
}

func TestRemoteAddresses(t *testing.T) {
	root := repo(t)
	d := &Database{Key: "LOCAL", Source: "SRC"}
	g := postgres{p: Project{Database: d}, ctx: t.Context()}
	put(t, root, ".env", "SRC=postgresql://example.invalid/db\n")
	if e := g.checkAddresses(root); e == nil || !strings.Contains(e.Error(), "SRC") {
		t.Fatal("unchecked source")
	}
	d.AllowRemote = []string{"SRC"}
	put(t, root, "app/.env.production", "ANALYTICS=postgresql://example.invalid/db\nANALYTICS=postgresql://localhost/db\n")
	if e := g.checkAddresses(root); e == nil || !strings.Contains(e.Error(), "ANALYTICS") || strings.Contains(e.Error(), "example.invalid") {
		t.Fatal("missed nested key or leaked address")
	}
	d.AllowRemote = []string{"ANALYTICS", "SRC"}
	must(t, g.checkAddresses(root))
	put(t, root, ".env", "LOCAL=postgres://localhost/db?host=example.invalid\n")
	if g.checkAddresses(root) == nil {
		t.Fatal("accepted an override")
	}
}

func TestSeedLocal(t *testing.T) {
	p := Project{Name: "demo", Repo: repo(t), Database: &Database{Key: "LOCAL_DB"}}
	n, main := checkoutFixture(t, p)
	put(t, main, ".env", "SAMPLE='a b'\nPRIVATE=here\nLOCAL_DB=skip\nSHARED=skip\n")
	v := book{Items: map[string]entry{".env\x00PRIVATE": {Mode: "local"}, ".env\x00SHARED": {Raw: []byte("different")}, ".env\x00PRODUCTION": {Mode: "kept on another"}}}
	root := filepath.Join(t.TempDir(), "new")
	gitOK(t, main, "worktree", "add", "--detach", root)
	absent, e := seedLocal(t.Context(), n, p, root, v)
	must(t, e)
	if len(absent) != 0 || read(t, root, ".env") != "PRIVATE=here\nSAMPLE='a b'\n" {
		t.Fatal("wrong local keys")
	}
	must(t, os.Remove(filepath.Join(root, ".env")))
	p.Live = true
	absent, e = seedLocal(t.Context(), n, p, root, v)
	must(t, e)
	if len(absent) != 1 || !missing(filepath.Join(root, ".env")) {
		t.Fatal("read live main or did not warn")
	}
}

func TestOnlyAndCloneFailure(t *testing.T) {
	p := Project{Name: "demo", Repo: repo(t), Only: []string{"one", "two"}, Off: []string{"two"}}
	if !p.enabled("one") || p.enabled("two") || p.enabled("new") {
		t.Fatal("wrong machine selection")
	}
	n := &node.Node{Home: t.TempDir(), Identity: node.Identity{Name: "one"}}
	bin := t.TempDir()
	put(t, bin, "git", "#!/bin/sh\nfor last do :; done\nif test -d \"$last\"; then touch \"$last/partial\"; fi\nexit 1\n")
	must(t, os.Chmod(filepath.Join(bin, "git"), 0700))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if _, e := syncOne(t.Context(), n, p, false); e == nil || !missing(p.dir(n)) {
		t.Fatal("left a partial checkout")
	}
}

func TestRedaction(t *testing.T) {
	root := repo(t)
	put(t, root, ".env", "REGION=us\nFLAG=1\nLEVEL=error\nSAMPLE=synthetic-example\n")
	r := diagnostics(t.Context(), Project{}, root)
	var out bytes.Buffer
	r.log = &out
	io.WriteString(r, "error status=101 synthetic-\033[31mexample\033[0m\n")
	if out.String() != "error status=101 [redacted]\n" {
		t.Fatal("redaction missed colour or removed useful text")
	}
	out.Reset()
	c := &cli.Ctx{Context: t.Context(), Node: &node.Node{Home: root}, Dir: root, In: strings.NewReader("status=200 took=12ms ./src/deeply/nested/folder/focus.ts:112\n"), Out: &out}
	must(t, filterLogs(c))
	if out.String() != "status=200 took=12ms ./src/deeply/nested/folder/focus.ts:112\n" {
		t.Fatal("hid ordinary diagnostics")
	}
}

func TestPrivateTemp(t *testing.T) {
	root := repo(t)
	for _, ignored := range []bool{false, true} {
		if ignored {
			put(t, root, ".gitignore", ".env*\n")
		}
		tmp, e := privateTemp(t.Context(), root, filepath.Join(root, ".env"))
		must(t, e)
		_, e = tmp.WriteString("synthetic")
		must(t, e)
		must(t, tmp.Close())
		if (filepath.Dir(tmp.Name()) == root) != ignored {
			t.Fatal("wrong temporary directory")
		}
		if strings.Contains(gitOK(t, root, "status", "--porcelain", "-uall"), filepath.Base(tmp.Name())) {
			t.Fatal("Git could see temporary file")
		}
		must(t, os.Remove(tmp.Name()))
	}
}

func TestOtherDatabases(t *testing.T) {
	root := repo(t)
	g := postgres{ctx: t.Context(), n: &node.Node{}, port: "5111", p: Project{Database: &Database{Key: "LOCAL"}}}
	for _, pair := range []string{"URL=' postgresql+asyncpg://example.invalid/db '", "URL=postgresql+psycopg2://example.invalid/db", "URL=jdbc:postgresql://example.invalid/db", "URL=postgis://example.invalid/db", "URL=postgres://localhost:5111/other", "PGHOST=example.invalid", "DB_HOST = 'example.invalid'", "DATABASE_HOST=example.invalid", "DB_USER=app", "PGPORT=5432", "URL='host = example.invalid dbname = test'"} {
		put(t, root, ".env", pair+"\n")
		k, v, _ := strings.Cut(pair, "=")
		k = strings.TrimSpace(k)
		if e := g.checkAddresses(root, "lynk_tree_x"); e == nil || !strings.Contains(e.Error(), k) || strings.Contains(e.Error(), "example.invalid") {
			t.Fatal("missed or exposed", k)
		}
		if checkDB(&Database{Key: "LOCAL", Also: map[string]string{k: v}}) == nil {
			t.Fatal("accepted unsafe also", k)
		}
	}
	put(t, root, ".env", "LOCAL="+g.address("lynk_tree_x")+"\n")
	must(t, g.checkAddresses(root, "lynk_tree_x"))
}
