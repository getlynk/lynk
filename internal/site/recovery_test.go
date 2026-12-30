package site

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/service"
)

func TestStaticPrivacyAndRetention(t *testing.T) {
	t.Parallel()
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
	for _, v := range []string{m.Config(), "/var/lib/docker", "/private/var/lib/docker", filepath.Join(m.Home, ".t3"), filepath.Join(m.Home, ".claude"), filepath.Join(m.Home, ".codex")} {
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
func TestUncertainSwitch(t *testing.T) {
	t.Parallel()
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

// A swap of two folders breaks off after the first one, and after the second.
func TestInterruptedSwaps(t *testing.T) {
	slow(t)
	t.Parallel()
	testHelper(t)
	row := func(v Folder) string { return string(fileBytes(filepath.Join(v.Host, "row"))) }
	folders := func(t *testing.T) []Folder {
		return []Folder{{Host: t.TempDir(), Inside: "/db"}, {Host: t.TempDir(), Inside: "/files"}}
	}
	start := func(t *testing.T) (*manager, *job, Site) {
		m := setup(t).hosts["two"]
		j := m.lock("demo")
		t.Cleanup(j.unlock)
		s := Site{Name: "demo", Kind: "stack", On: "two", Stopped: time.Now(), Backup: &Backup{To: "one"}, Data: folders(t)}
		for _, v := range s.Data {
			write(t, filepath.Join(v.Host, "row"), "backup")
		}
		return m, j, s
	}
	breakAt := func(i int) func(int) error {
		return func(index int) error {
			if index == i {
				return context.Canceled
			}
			return nil
		}
	}
	t.Run("restore", func(t *testing.T) {
		t.Parallel()
		m, j, s := start(t)
		direct(t, s.Data[0].Host, s.Data[1].Host)
		_, e := j.backup(t.Context(), s)
		must(t, e)
		for _, v := range s.Data {
			write(t, filepath.Join(v.Host, "row"), "current")
		}
		for i := range s.Data {
			m.afterSwap = breakAt(i)
			if e := j.restore(t.Context(), s, request{}); e == nil {
				t.Fatal("expected interruption")
			}
			for _, v := range s.Data {
				if row(v) != "current" {
					t.Fatal("mixed restore")
				}
			}
			if exists(j.path(journal)) {
				t.Fatal("rollback did not finish")
			}
		}
		must(t, j.cleanBefore(t.Context(), s))
	})
	t.Run("move", func(t *testing.T) {
		t.Parallel()
		m, j, s := start(t)
		direct(t, s.Data[0].Host, s.Data[1].Host)
		body, e := j.stream(t.Context(), s, snapshot{}, true)
		must(t, e)
		sent, e := io.ReadAll(body)
		body.Close()
		must(t, e)
		for i := range s.Data {
			m.afterSwap = breakAt(i)
			dest := s
			dest.Data = folders(t)
			direct(t, dest.Data[0].Host, dest.Data[1].Host)
			if j.receive(t.Context(), bytes.NewReader(sent), dest) == nil {
				t.Fatal("expected move interruption")
			}
			for k, v := range dest.Data {
				files, err := os.ReadDir(v.Host)
				must(t, err)
				if len(files) != 1 || !strings.HasPrefix(files[0].Name(), ".lynk-before-") || row(s.Data[k]) != "backup" {
					t.Fatal("partial move or damaged source")
				}
			}
			must(t, j.cleanBefore(t.Context(), dest))
		}
	})
}
func TestPartialCleanup(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	nw := setup(t)
	n := nw.Node["one"]
	path := t.TempDir()
	write(t, filepath.Join(path, "compose.yaml"), "services:\n  web:\n    image: alpine\n    ports: ['80']\n    volumes: ['/srv/demo:/files']\n    depends_on: [db]\n  db:\n    image: db\n    ports: ['5432:5432']\n")
	src, e := scan(t.Context(), path, nil)
	must(t, e)
	s := Site{Name: "demo", Service: "web"}
	if _, e = detect(t.Context(), n, &s, src); e == nil {
		t.Fatal("implicit host authorization")
	}
	s.Data = []Folder{{Host: "/srv/demo", Inside: "/files"}}
	_, e = detect(t.Context(), n, &s, src)
	must(t, e)
	if len(s.Data) != 1 {
		t.Fatal("unexpected mount")
	}
	doc, e := manifest(t.Context(), n, &s, path, "v1")
	must(t, e)
	services := doc["services"].(object)
	if web := services["web-v1"].(object); web["ports"].([]string)[0] != "127.0.0.1::80" || web["depends_on"].(object)["db-v1"] == nil || services["db-v1"].(object)["ports"] != nil {
		t.Fatal("lost dependency or exposed database")
	}
	if mounts(&Site{Data: []Folder{{Host: filepath.Join(path, "missing"), Inside: "/db"}}}) == nil {
		t.Fatal("accepted missing disk folder")
	}
}
