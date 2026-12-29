package site

import (
	"context"
	"crypto/rand"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/service"
)

func TestLiveDatabase(t *testing.T) {
	slow(t)
	testHelper(t)
	nw := setup(t)
	m := nw.hosts["two"]
	ctx := t.Context()
	for _, img := range []string{"postgres:16-alpine", "alpine:latest"} {
		if docker.Command(ctx, m.Node, "image", "inspect", img).Run() != nil {
			t.Skip("needs local " + img)
		}
	}
	name := "test-" + strings.ToLower(rand.Text()[:10])
	j := m.lock(name)
	defer j.unlock()
	s := Site{Name: name, Kind: "stack", Version: 1, On: "two", Service: "web", Inner: 8080, Compose: "compose.yaml", Port: 8801, Backup: &Backup{To: "one", Keep: 2}}
	dir := filepath.Join(j.version(1), "source")
	write(t, filepath.Join(dir, s.Compose), `services:
  db:
    image: postgres:16-alpine
    environment: {POSTGRES_HOST_AUTH_METHOD: trust}
    healthcheck: {test: ["CMD", "pg_isready", "-U", "postgres"], interval: 1s, retries: 30}
  migrate:
    image: alpine:latest
    command: ["true"]
  web:
    image: alpine:latest
    volumes: ["./work:/work"]
    command: [nc, -ll, -p, '8080', -e, printf, 'HTTP/1.0 200 OK\r\n\r\n']
`)
	write(t, j.path("env"), "")
	d := deployment{Version: 1, Slot: "v1", File: j.path("runs", "v1", "compose.json")}
	doc, e := manifest(ctx, j.Node, &s, dir, d.Slot)
	must(t, e)
	for _, group := range []string{"services", "networks"} {
		for _, v := range doc[group].(object) {
			v.(object)["labels"] = object{"lynk-test": "lynk-" + name}
		}
	}
	must(t, prepareImages(ctx, j.Node, &s, &d, doc))
	for _, key := range []string{"web-v1", "db-v1"} {
		service := doc["services"].(object)[key].(object)
		mount := service["volumes"].([]any)[0].(object)
		if service["restart"] != "on-failure" || !strings.HasPrefix(mount["source"].(string), j.path("data")+"/") || mount["bind"].(object)["create_host_path"] != false {
			t.Fatal(key, "unsafe defaults")
		}
	}
	defer func() {
		must(t, down(context.Background(), j.Node, name, d))
		must(t, j.clearManaged(context.Background()))
	}()
	must(t, up(ctx, j.Node, s, &d))
	j.live = d
	must(t, node.WriteJSON(j.path("live.json"), d))
	sql := func(query string) (string, error) {
		return compose(ctx, j.Node, name, d, "exec", "-T", "db-v1", "psql", "-U", "postgres", "-Atqc", query)
	}
	_, e = sql("CREATE TABLE rows_test (id int); INSERT INTO rows_test VALUES (1)")
	must(t, e)
	db, e := compose(ctx, j.Node, name, d, "ps", "-q", "db-v1")
	must(t, e)
	must(t, docker.Command(ctx, j.Node, "kill", strings.TrimSpace(db)).Run())
	if servicesReady(ctx, j.Node, s, d) != nil {
		must(t, up(ctx, j.Node, s, &d))
	}
	nw.Wait("database restart", func() bool { _, e := sql("select 1"); return e == nil })
	writer, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for writer.Err() == nil {
			if _, e := compose(writer, j.Node, name, d, "exec", "-T", "db-v1", "psql", "-U", "postgres", "-Atqc", "INSERT INTO rows_test VALUES (2)"); e != nil {
				return
			}
		}
	}()
	_, e = j.backup(ctx, s)
	cancel()
	<-done
	must(t, e)
	d = j.live
	must(t, down(ctx, j.Node, name, d))
	held, e := net.Listen("tcp", local(d.Port))
	must(t, e)
	if owns(ctx, j.Node, d.ID, d.Target) {
		t.Fatal("stale route")
	}
	held.Close()
	must(t, j.clearManaged(ctx))
	j.live = deployment{}
	s.Stopped = time.Now()
	must(t, j.restore(ctx, s, request{}))
	must(t, up(ctx, j.Node, s, &d))
	result, e := sql("select count(*) from rows_test where id=1")
	must(t, e)
	if strings.TrimSpace(result) != "1" {
		t.Fatal("missing original row")
	}
}
func TestStaticPrivacyAndRetention(t *testing.T) {
	nw := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "ok")
	for _, p := range []string{".git", ".envrc", ".pypirc", "sub/.htpasswd", "x.tfstate", "secret/.claude/config"} {
		write(t, filepath.Join(dir, p), "hidden")
		w := httptest.NewRecorder()
		must(t, (route{Root: dir}).ServeHTTP(w, httptest.NewRequest("GET", "/"+p, nil), nil))
		if w.Code != 404 {
			t.Fatal(p)
		}
	}
	write(t, filepath.Join(dir, ".well-known", "check"), "ok")
	must(t, os.Chmod(filepath.Join(dir, "index.html"), 0755))
	for range 4 {
		nw.call(true, "publish", "demo", dir)
	}
	base := nw.Node["two"].Data("sites", "demo", "versions")
	if exists(filepath.Join(base, "1")) || exists(filepath.Join(base, "4", "source", ".envrc")) || !exists(filepath.Join(base, "4", "source", ".well-known", "check")) {
		t.Fatal("wrong upload or retention")
	}
	fi, e := os.Stat(filepath.Join(base, "4", "source", "index.html"))
	must(t, e)
	if fi.Mode().Perm() != 0755 {
		t.Fatal("wrong mode")
	}
}
func TestRecoveryGuards(t *testing.T) {
	nw := setup(t)
	m := nw.hosts["one"]
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "ok")
	nw.call(true, "publish", "demo", dir, "--on", "one")
	j := m.lock("demo")
	defer j.unlock()
	must(t, os.Remove(j.path("live.json")))
	j.live = deployment{}
	j.st.Cert = time.Now().AddDate(1, 0, 0)
	j.inspect(t.Context(), nw.site())
	if j.live.Version != 1 {
		t.Fatal("missing route not recovered")
	}
	if _, err := j.backup(t.Context(), Site{Name: "unknown", Kind: "stack", Backup: &Backup{To: "two"}}); err == nil {
		t.Fatal("accepted unknown live slot")
	}
	for _, v := range []string{"/var/lib/docker", "/private/var/lib/docker", filepath.Join(m.Home, ".t3"), filepath.Join(m.Home, ".claude"), filepath.Join(m.Home, ".codex")} {
		if safeMount(m.Node, v) == nil {
			t.Fatal(v)
		}
	}
	orig, remove := lookUnit, removeUnit
	defer func() { lookUnit = orig; removeUnit = remove }()
	lookUnit = func(context.Context, string) (service.State, error) { return service.State{Exists: true}, nil }
	removed := ""
	removeUnit = func(_ context.Context, name string) error { removed = name; return nil }
	must(t, tunnelCleanup(t.Context(), m.Node))
	if removed != "lynk-tunnel" {
		t.Fatal("old tunnel active")
	}
	path := m.Data("backup-disks.json")
	must(t, node.WriteJSON(path, map[string]string{dir: dir}))
	if m.backupDisk(dir) == nil {
		t.Fatal("missing backup mount accepted")
	}
}
func TestMoveFailureRestarts(t *testing.T) {
	nw := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "ok")
	nw.call(true, "publish", "demo", dir)
	link := nw.Node["two"].Data("sites", "demo", "data", "link")
	must(t, os.MkdirAll(filepath.Dir(link), 0700))
	must(t, os.Symlink("missing", link))
	nw.call(false, "move", "demo", "one")
	if s := nw.site(); !active(s) || s.On != "two" {
		t.Fatal("failed move left source stopped")
	}
}
func TestUncertainSwitch(t *testing.T) {
	nw := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "ok")
	nw.call(true, "publish", "demo", dir)
	m := nw.hosts["two"]
	nw.Wait("settings", func() bool { _, err := Get(m.Settings(), "demo"); return err == nil })
	j := m.lock("demo")
	defer j.unlock()
	// The daemon may have committed the switch but not yet recorded the
	// copy ID or the mount list. Replaying the journal must do both once.
	v := j.st.Versions[0]
	v.Copy = time.Now().UTC().Format(stamp)
	secret := rand.Text()
	update := upgrade{Version: v, Left: []DataMount{{Name: "files"}}, doc: object{"environment": secret}}
	must(t, j.mark(restoreRecord{Next: &j.live, Update: &update}, "live"))
	if strings.Contains(string(fileBytes(j.path(journal))), secret) {
		t.Fatal("journal contains the raw Compose model")
	}
	j.recover(t.Context(), nw.site())
	var saved release
	must(t, read(filepath.Join(j.version(1), "version.json"), &saved))
	if saved.Copy != v.Copy || len(saved.Left) != 1 || len(j.st.Versions) != 1 || j.st.Versions[0].Copy != v.Copy || len(j.st.Left) != 1 || exists(j.path(journal)) {
		t.Fatal("lost upgrade details after restart")
	}
	must(t, j.mark(restoreRecord{Next: &deployment{Version: 2}}, "swapped"))
	nw.Stop("one")
	j.inspect(t.Context(), Site{})
	if j.st.State != "waiting" || !exists(j.path(journal)) {
		t.Fatal("started despite ambiguity")
	}
}

func TestInterruptedSwaps(t *testing.T) {
	slow(t)
	testHelper(t)
	nw := setup(t)
	ctx := t.Context()
	m := nw.hosts["two"]
	j := m.lock("demo")
	defer j.unlock()
	s := Site{Name: "demo", Kind: "stack", On: "two", Stopped: time.Now(), Backup: &Backup{To: "one"}, Data: []Folder{{Host: t.TempDir(), Inside: "/db"}, {Host: t.TempDir(), Inside: "/files"}}}
	for _, v := range s.Data {
		write(t, filepath.Join(v.Host, "row"), "backup")
	}
	_, e := j.backup(ctx, s)
	must(t, e)
	for _, v := range s.Data {
		write(t, filepath.Join(v.Host, "row"), "current")
	}
	for i := range s.Data {
		m.afterSwap = func(index int) error {
			if index == i {
				return context.Canceled
			}
			return nil
		}
		if e := j.restore(ctx, s, request{}); e == nil {
			t.Fatal("expected interruption")
		}
		for _, v := range s.Data {
			if string(fileBytes(filepath.Join(v.Host, "row"))) != "current" {
				t.Fatal("mixed restore")
			}
		}
		if exists(j.path(journal)) {
			t.Fatal("rollback did not finish")
		}
		must(t, j.cleanBefore(ctx, s))
		dest := s
		dest.Data = []Folder{{Host: t.TempDir(), Inside: "/db"}, {Host: t.TempDir(), Inside: "/files"}}
		body, err := j.stream(ctx, s, snapshot{}, true)
		must(t, err)
		err = j.receive(ctx, body, dest)
		body.Close()
		if err == nil {
			t.Fatal("expected move interruption")
		}
		for k, v := range dest.Data {
			files, err := os.ReadDir(v.Host)
			must(t, err)
			if len(files) != 1 || !strings.HasPrefix(files[0].Name(), ".lynk-before-") || string(fileBytes(filepath.Join(s.Data[k].Host, "row"))) != "current" {
				t.Fatal("partial move or damaged source")
			}
		}
		must(t, j.cleanBefore(ctx, dest))
	}
}
func TestPartialCleanup(t *testing.T) {
	nw := setup(t)
	m := nw.hosts["one"]
	root := m.Data("site-backups", "demo")
	must(t, m.backupDisk(root))
	complete := filepath.Join(root, time.Now().UTC().Format(stamp))
	write(t, filepath.Join(complete, "entry"), "kept")
	paths := []string{m.Data("sites", "demo", ".move-1"), m.Data("sites", "demo", ".restore-2"), filepath.Join(root, ".warm"), filepath.Join(root, "."+time.Now().UTC().Format(stamp))}
	for _, p := range paths {
		write(t, filepath.Join(p, "entry"), "incomplete")
	}
	m.cleanPartials()
	for _, p := range paths {
		if exists(p) {
			t.Fatal("leftover", p)
		}
	}
	if !exists(complete) {
		t.Fatal("removed completed copy")
	}
}
func TestMountPlan(t *testing.T) {
	nw := setup(t)
	n := nw.Node["one"]
	path := t.TempDir()
	write(t, filepath.Join(path, "compose.yaml"), "services:\n  web:\n    image: alpine\n    ports: ['80']\n    volumes: ['/srv/demo:/files']\n")
	src, e := scan(t.Context(), path, nil)
	must(t, e)
	s := Site{Name: "demo"}
	if _, e = detect(t.Context(), n, &s, src); e == nil {
		t.Fatal("implicit host authorization")
	}
	s.Data = []Folder{{Host: "/srv/demo", Inside: "/files"}}
	_, e = detect(t.Context(), n, &s, src)
	must(t, e)
	if len(s.Data) != 1 {
		t.Fatal("unexpected mount")
	}
	if mounts(&Site{Data: []Folder{{Host: filepath.Join(path, "missing"), Inside: "/db"}}}) == nil {
		t.Fatal("accepted missing disk folder")
	}
}

func TestExcludedData(t *testing.T) {
	nw := setup(t)
	j := nw.hosts["two"].lock("demo")
	defer j.unlock()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "item"), "keep")
	write(t, j.path("data", "cache", "item"), "skip")
	write(t, j.path("data", "file"), "copy")
	s := Site{Name: "demo", Kind: "static", Data: []Folder{{Host: dir, Inside: "/files"}}, Backup: &Backup{To: "one", Exclude: []string{dir, "cache"}}}
	snap, err := j.inventory(t.Context(), s)
	must(t, err)
	if !snap.skipped("host0") || len(snap.Folders["data"]) != 2 || len(snap.Omitted["data"]) != 1 {
		t.Fatal("wrong exclusions")
	}
}

func startupFixture(t *testing.T, script string) (*network, string, string) {
	n := setup(t)
	if docker.Command(t.Context(), n.Node["two"], "image", "inspect", "alpine:latest").Run() != nil {
		t.Skip("requires local Alpine")
	}
	name := "test-" + strings.ToLower(rand.Text()[:10])
	dir := t.TempDir()
	write(t, filepath.Join(dir, "compose.yaml"), `services:
  web:
    image: alpine:latest
    labels: {lynk-test: lynk-`+name+`}
    ports: ["80"]
    stop_grace_period: 1s
    volumes: ["./work:/work"]
    command: [sh, -c, '`+strings.ReplaceAll(script, "$", "$$")+`']
networks:
  default:
    labels: {lynk-test: lynk-`+name+`}
`)
	cleanupStack(t, n, name)
	return n, name, dir
}
func cleanupStack(t *testing.T, n *network, name string) {
	t.Cleanup(func() {
		ctx := context.Background()
		for _, kind := range []string{"container", "network"} {
			ids, e := docker.Output(ctx, n.Node["two"], kind, "ls", "-aq", "--filter", "label=lynk-test=lynk-"+name)
			if kind == "network" {
				ids, e = docker.Output(ctx, n.Node["two"], kind, "ls", "-q", "--filter", "label=lynk-test=lynk-"+name)
			}
			must(t, e)
			for _, id := range strings.Fields(ids) {
				_, e = docker.Output(ctx, n.Node["two"], kind, "rm", "-f", id)
				must(t, e)
			}
		}
	})

}

const serveAfter = `exec nc -ll -p 80 -e printf "HTTP/1.0 200 OK\r\n\r\n"`

func TestAppRestartsOnce(t *testing.T) {
	slow(t)
	n, name, dir := startupFixture(t, "if ! test -e /work/retry; then touch /work/retry; echo waiting; sleep 2; exit 1; fi; "+serveAfter)
	if out, ok := runSite(t, "publish", name, dir, "--on", "two"); !ok {
		t.Fatal(out)
	}
	n.call(true, "stop", name)
}
func TestStopWhileStarting(t *testing.T) {
	slow(t)
	n, name, dir := startupFixture(t, "echo upgrading tables; sleep 6; "+serveAfter)
	if out, ok := runSite(t, "publish", name, dir, "--on", "two"); !ok {
		t.Fatal(out)
	}
	n.call(true, "stop", name)
	done := make(chan bool, 1)
	go func() { _, ok := runSite(t, "start", name); done <- ok }()
	n.Wait("start began", func() bool { _, ok := n.hosts["two"].starting.Load(name); return ok })
	n.Wait("starting logs", func() bool {
		out, ok := runSite(t, "logs", name)
		return ok && strings.Contains(out, "upgrading tables")
	})
	_, stopped := runSite(t, "stop", name)
	if <-done || !stopped {
		t.Fatal("stop did not interrupt start")
	}
}
func TestFailedAppLog(t *testing.T) {
	slow(t)
	_, name, dir := startupFixture(t, "echo cannot open table users; sleep 1; exit 1")
	old := startupLimit
	startupLimit = 6 * time.Second
	defer func() { startupLimit = old }()
	if _, ok := runSite(t, "publish", name, dir, "--on", "two"); ok {
		t.Fatal("started")
	}
	if logs, _ := runSite(t, "logs", name); !strings.Contains(logs, "cannot open table users") {
		t.Fatal("lost the app's last lines")
	}
}

func TestFamilyStack(t *testing.T) {
	slow(t)
	testHelper(t)
	db, cache := os.Getenv("LYNK_TEST_MARIADB_IMAGE"), os.Getenv("LYNK_TEST_MEMCACHED_IMAGE")
	if db == "" || cache == "" {
		t.Skip("set local MariaDB and memcached test images")
	}
	n := threeMachines(t)
	ctx := t.Context()
	m := n.hosts["two"]
	for _, img := range []string{db, cache, "alpine:latest"} {
		if docker.Command(ctx, m.Node, "image", "inspect", img).Run() != nil {
			t.Skip("needs local images")
		}
	}
	name := "test-" + strings.ToLower(rand.Text()[:10])
	src, dst, dir := t.TempDir(), t.TempDir(), t.TempDir()
	for _, root := range []string{src, dst} {
		for _, sub := range []string{"shared", "db"} {
			must(t, os.MkdirAll(filepath.Join(root, sub), 0755))
		}
		t.Cleanup(func() {
			j := &job{manager: m, name: name, dir: dir}
			must(t, j.volume(context.Background(), root, true, nil, nil, `find . -mindepth 1 -delete`))
		})
	}
	cleanupStack(t, n, name)
	write(t, filepath.Join(src, "shared", "photo"), "original")
	file := filepath.Join(dir, "compose.yaml")
	doc := `services:
  db:
    image: ` + db + `
    labels: &labels {lynk-test: lynk-` + name + `}
    volumes: ['` + src + `/db:/var/lib/mysql']
    environment: {MARIADB_ALLOW_EMPTY_ROOT_PASSWORD: '1'}
    healthcheck: {test: ["CMD", "healthcheck.sh", "--connect", "--innodb_initialized"], interval: 1s, retries: 40}
  cache:
    image: ` + cache + `
    labels: *labels
  web:
    image: alpine:latest
    labels: *labels
    volumes: ['` + src + `/shared:/shared']
    ports: ['80']
    stop_grace_period: 1s
    command: [sh, -c, '` + serveAfter + `']
networks:
  default:
    labels: *labels
`
	write(t, file, doc)
	run := func(args ...string) {
		t.Helper()
		if out, ok := runSite(t, args...); !ok {
			t.Fatal(out)
		}
	}
	run("publish", name, dir, "--on", "two", "--keep", "--wait", "2m", "--service", "web", "--data", src+"/db:/var/lib/mysql", "--data", src+"/shared:/shared", "--to", "one")
	j := m.lock(name)
	var s Site
	n.Wait("published stack", func() bool { var e error; s, e = Get(m.Settings(), name); return e == nil && s.Version == 1 })
	if s.Wait != "2m" {
		t.Fatal("wait lost")
	}
	// Simulate power loss with a stale deployment and a late disk. No mount
	// or boot settings on the test machine are touched.
	id := j.live.ID
	j.live.Disks.Boot = "before-reboot"
	must(t, node.WriteJSON(j.path("live.json"), j.live))
	if s.matches(j.live) {
		t.Fatal("stale boot accepted")
	}
	must(t, os.Rename(src+"/shared", src+"/late"))
	j.inspect(ctx, s)
	if j.st.State != "waiting" || j.live.ID != "" {
		t.Fatal("serving absent disk", j.st.State)
	}
	must(t, os.Rename(src+"/late", src+"/shared"))
	j.inspect(ctx, s)
	if j.live.ID == id || j.live.ID == "" || !s.matches(j.live) {
		t.Fatal("stale app after reboot", j.st.Text)
	}
	j.unlock()
	sql := func(on, stmt string) string {
		t.Helper()
		j := n.hosts[on].lock(name)
		defer j.unlock()
		out, e := compose(ctx, j.Node, name, j.live, "exec", "-T", "db-"+j.live.Slot, "mariadb", "-N", "-B", "-e", stmt)
		must(t, e)
		return strings.TrimSpace(out)
	}
	sql("two", "CREATE DATABASE family; CREATE TABLE family.photos (id INT); INSERT INTO family.photos VALUES (7)")
	run("backup", name)
	write(t, file, strings.Replace(doc, serveAfter, "echo migration-stopped; sleep 120", 1))
	out, ok := runSite(t, "publish", name, dir, "--wait", "12s")
	if ok || !strings.Contains(out, "migration-stopped") || !strings.Contains(out, "12s") {
		t.Fatal("missing failed upgrade output")
	}
	if !strings.Contains(n.call(true, "logs", name), "migration-stopped") {
		t.Fatal("restart overwrote logs")
	}
	sql("two", "DELETE FROM family.photos")
	write(t, src+"/shared/photo", "changed")
	run("restore", name)
	verify := func(on, root string) {
		t.Helper()
		if sql(on, "SELECT id FROM family.photos") != "7" || string(fileBytes(root+"/shared/photo")) != "original" {
			t.Fatal("data changed on " + on)
		}
	}
	verify("two", src)
	for _, dest := range []struct{ on, root string }{{"three", dst}, {"two", src}} {
		run("move", name, dest.on, "--data", dest.root+"/shared:/shared", "--data", dest.root+"/db:/var/lib/mysql")
		verify(dest.on, dest.root)
	}
	run("stop", name)
}

func TestMoveComposeFolders(t *testing.T) {
	slow(t)
	for _, gone := range []bool{false, true} {
		t.Run(map[bool]string{true: "recovery", false: "move"}[gone], func(t *testing.T) {
			testHelper(t)
			n := threeMachines(t)
			if docker.Command(t.Context(), n.Node["two"], "image", "inspect", "alpine:latest").Run() != nil {
				t.Skip("needs local Alpine")
			}
			name := "test-" + strings.ToLower(rand.Text()[:10])
			dir, src, dst := t.TempDir(), t.TempDir(), t.TempDir()
			cleanupStack(t, n, name)
			write(t, src+"/photos/image", "family")
			write(t, dir+"/compose.yaml", `services:
  web:
    image: alpine:latest
    labels: &labels {lynk-test: lynk-`+name+`}
    volumes: ['`+src+`:/shared']
    ports: ['80']
    stop_grace_period: 1s
    command: [sh, -c, '`+serveAfter+`']
  worker:
    image: alpine:latest
    labels: *labels
    volumes: ['`+src+`/photos:/images:ro']
    command: [sh, -c, 'test -f /images/image && exec sleep 3600']
    stop_grace_period: 1s
networks:
  default:
    labels: *labels
`)
			run := func(args ...string) {
				t.Helper()
				if out, ok := runSite(t, args...); !ok {
					t.Fatal(out)
				}
			}
			run("publish", name, dir, "--on", "two", "--service", "web", "--wait", "45s", "--data", src+":/shared", "--to", "one")
			args := []string{"move", name, "three", "--data", dst + ":/shared"}
			if gone {
				run("backup", name)
				run("stop", name)
				n.Stop("two")
				must(t, os.Rename(src+"/photos", src+"/old"))
				args = append(args, "--gone")
			}
			run(args...)
			if string(fileBytes(dst+"/photos/image")) != "family" {
				t.Fatal("missing file")
			}
			j := n.hosts["three"].lock(name)
			defer j.unlock()
			if j.live.File == "" || strings.Contains(string(fileBytes(j.live.File)), src+"/photos") {
				t.Fatal("old bind retained")
			}
			must(t, j.stop(t.Context()))
			must(t, j.cleanSaved(t.Context()))
		})
	}
}

func TestGuardedRouteAndFolderAccess(t *testing.T) {
	slow(t)
	testHelper(t)
	n := setup(t)
	j := n.hosts["two"].lock("demo")
	defer j.unlock()
	dir := t.TempDir()
	s := Site{Kind: "stack", Name: "demo", Data: []Folder{{Host: dir, Inside: "/shared"}}}
	disks := s.disks()
	if !disks.current() {
		t.Fatal("new deployment was stale")
	}
	before := disks.Boot
	disks.Boot = "old"
	check := func() {
		w := httptest.NewRecorder()
		h := route{ID: "old", Disks: &disks}
		must(t, h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil), nil))
		if w.Code != 503 {
			t.Fatal("accepted stale deployment")
		}
	}
	check()
	disks.Boot = before
	must(t, os.Rename(dir, dir+"-old"))
	t.Cleanup(func() { must(t, os.Remove(dir+"-old")) })
	must(t, os.Mkdir(dir, 0700))
	if disks.current() {
		t.Fatal("changed directory was still current")
	}
	check()
	defer delayDocker(t, "mktemp\\ .lynk-transfer-", `echo "permission denied" >&2; exit 1`)()
	e := j.access(t.Context(), s)
	if e == nil || !strings.Contains(e.Error(), dir) || !strings.Contains(e.Error(), "owner") || !strings.Contains(e.Error(), "docker setting") {
		t.Fatal(e)
	}
	s.Data[0].Read = true
	must(t, j.access(t.Context(), s))
}
