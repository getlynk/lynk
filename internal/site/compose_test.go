package site

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/node"
)

// The tests here start real Compose apps. They take longest, and the name of this file lets Go start them early.

// startupFixture is an app that writes "record" into its folder and serves.
func startupFixture(t *testing.T) (*network, string, string) {
	t.Helper()
	needImage(t, "alpine:latest")
	n := setup(t)
	name, dir := "test-"+strings.ToLower(rand.Text()[:10]), t.TempDir()
	write(t, filepath.Join(dir, "compose.yaml"), `services:
  web:
    image: alpine:latest
    labels: {lynk-test: lynk-`+name+`}
    ports: ["80"]
    init: true
    stop_grace_period: 1s
    volumes: ["./work:/work"]
    command: [sh, -c, 'touch /work/record; `+serveAfter+`']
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

func TestGuardedRouteAndFolderAccess(t *testing.T) {
	slow(t)
	t.Parallel()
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
	defer delayDocker(t, "src="+dir+",dst=/work*mktemp\\ .lynk-transfer-", `echo "permission denied" >&2; exit 1`)()
	e := j.access(t.Context(), s)
	if e == nil || !strings.Contains(e.Error(), dir) || !strings.Contains(e.Error(), "owner") || !strings.Contains(e.Error(), "docker setting") {
		t.Fatal(e)
	}
	s.Data[0].Read = true
	must(t, j.access(t.Context(), s))
}

// upgrades is a site with a key that has to be set and a folder that belongs to the app.
type upgrades struct {
	*network
	name, dir, site, file, raw, changed string
}

func upgradeFixture(t *testing.T) *upgrades {
	t.Helper()
	nw, name, dir := startupFixture(t)
	u := &upgrades{network: nw, name: name, dir: dir, site: nw.Node["two"].Data("sites", name), file: filepath.Join(dir, "compose.yaml")}
	u.raw = strings.Replace(string(fileBytes(u.file)), "    ports:", `    environment: ["ALIAS=${REQUIRED:?enter a name}", "WANTED"]
    ports:`, 1)
	u.changed = strings.Replace(u.raw, "./work:/work", "files:/work", 1) + "\nvolumes:\n  files: {}\n"
	write(t, u.file, u.raw)
	return u
}
func (u *upgrades) state() (v State) {
	u.t.Helper()
	must(u.t, read(filepath.Join(u.site, "state.json"), &v))
	return
}
func (u *upgrades) live() (d deployment) {
	u.t.Helper()
	must(u.t, read(filepath.Join(u.site, "live.json"), &d))
	return
}
func (u *upgrades) setKey() string {
	u.t.Helper()
	value := rand.Text()
	var b bytes.Buffer
	if u.main(u.t.Context(), strings.NewReader("REQUIRED="+value), &b, &b, "env", u.name, "--on", "two", "-") != 0 || strings.Contains(b.String(), value) {
		u.t.Fatal("failed to set key safely")
	}
	return value
}
func (u *upgrades) problem(code string, args ...string) string {
	u.t.Helper()
	var b bytes.Buffer
	if u.main(u.t.Context(), strings.NewReader(""), &b, io.Discard, append(slices.Clone(args), "--json")...) == 0 {
		u.t.Fatalf("expected %s", code)
	}
	out := b.String()
	var p struct {
		Code, Error string
		Next        []cli.Next
	}
	if json.Unmarshal([]byte(out), &p) != nil || p.Code != code || len(p.Next) == 0 || code != "keys_missing" && !p.Next[0].Ask {
		u.t.Fatalf("expected %s, got %s", code, p.Code)
	}
	// The offered command keeps the source and options of the refused one.
	for _, a := range args {
		if (code == "data_left_behind" || code == "backup_failed") && !strings.Contains(p.Next[0].Command, a) {
			u.t.Fatalf("%s is missing in %s", a, p.Next[0].Command)
		}
	}
	return p.Error
}

func TestSafeUpgrade(t *testing.T) {
	slow(t)
	t.Parallel()
	testHelper(t)
	t.Run("versions", func(t *testing.T) {
		t.Parallel()
		u := upgradeFixture(t)
		nw, name, dir, site, file := u.network, u.name, u.dir, u.site, u.file
		plan := nw.call(true, "publish", name, dir, "--dry-run", "--json")
		if !strings.Contains(plan, "enter a name") || !strings.Contains(plan, "WANTED") || !strings.Contains(plan, "no backup") || exists(site) {
			t.Fatal("plan changed site or missed warnings")
		}
		u.problem("keys_missing", "publish", name, dir)
		st := u.state()
		if len(st.Keys) != 2 || len(st.Steps) != 1 || exists(filepath.Join(site, "data")) {
			t.Fatal("built before checking keys")
		}
		value := u.setKey()
		nw.call(true, "publish", name, dir, "--to", "one", "--copies", "1", "--before", "web:touch /work/dump")
		first := u.live()
		show := nw.call(true, "show", name, "--json")
		if strings.Contains(show, value) || !strings.Contains(show, "WANTED") || !u.state().Keys[0].Set {
			t.Fatal("wrong site keys")
		}
		// Simulate an older deployment with only its generated Compose file.
		st = u.state()
		st.Mounts = nil
		must(t, node.WriteJSON(filepath.Join(site, "state.json"), st))
		write(t, file, u.changed)
		if out := nw.call(true, "publish", name, "--dry-run"); !strings.Contains(out, "--drop-data") {
			t.Fatal(out)
		}
		u.problem("data_left_behind", "publish", name)
		if u.live().ID != first.ID || exists(filepath.Join(site, "data", "files")) || !owns(t.Context(), nw.Node["two"], first.ID, first.Target) {
			t.Fatal("refusal affected the old site")
		}
		// A failed warm pass must leave the old version serving.
		nw.call(true, "set", name, "--backup-dir", filepath.Join(t.TempDir(), "missing"))
		u.problem("backup_failed", "publish", name, "--drop-data", "./work")
		if u.live().ID != first.ID || exists(filepath.Join(site, "data", "files")) {
			t.Fatal("failed backup affected the site")
		}
		nw.call(true, "set", name, "--backup-dir", "")
		store := nw.Node["one"].Data("site-backups", name)
		// Lose the staged transfer between the two passes. The previous version
		// must come back before the caller gets the failure.
		off := delayDocker(t, name+"*' down'", "mv "+shellName(filepath.Join(store, ".warm"))+" "+shellName(filepath.Join(store, "interrupted")))
		u.problem("backup_failed", "publish", name, "--drop-data", "./work")
		off()
		restored := u.live()
		if restored.ID == first.ID || restored.Version != 1 || !owns(t.Context(), nw.Node["two"], restored.ID, restored.Target) {
			t.Fatal("failed final pass did not restart the previous version")
		}
		nw.call(true, "backup", name)
		regular := backups(store)[0]
		starts := filepath.Join(t.TempDir(), "starts")
		off = delayDocker(t, name+"*' up -d'", "echo started >>"+shellName(starts))
		nw.call(true, "publish", name, "--drop-data", "./work")
		off()
		if string(fileBytes(starts)) != "started\n" {
			t.Fatal("upgrade should start just the new version")
		}
		st = u.state()
		if len(st.Left) != 1 || st.Left[0].Name != "./work" || !exists(filepath.Join(st.Left[0].Host, "dump")) || len(st.Versions) != 2 || st.Versions[1].Copy == "" {
			t.Fatal("missing old folder, dump or copy")
		}
		id := st.Versions[1].Copy
		var snap snapshot
		must(t, readManifest(filepath.Join(store, id), &snap))
		if snap.Code != 1 || !slices.ContainsFunc(snap.Folders["data"], func(e entry) bool { return filepath.Base(e.Path) == "dump" }) {
			t.Fatal("backup did not include the final changes")
		}
		u.problem("data_left_behind", "rollback", name, "1")
		if out := nw.call(true, "rollback", name, "1", "--drop-data", "files"); !strings.Contains(out, id) {
			t.Fatal("rollback lost the previous copy id")
		}
		if ids := backups(store); len(ids) != 2 || !slices.Contains(ids, regular) || !slices.Contains(ids, u.state().Versions[0].Copy) {
			t.Fatal("upgrade displaced regular backup or lost new copy")
		}
	})
	t.Run("settings", func(t *testing.T) {
		t.Parallel()
		u := upgradeFixture(t)
		nw, name, dir, site, file := u.network, u.name, u.dir, u.site, u.file
		u.setKey()
		nw.call(true, "publish", name, dir, "--to", "one", "--copies", "1")
		nw.call(true, "backup", name)
		store := nw.Node["one"].Data("site-backups", name)
		ids := backups(store)
		nw.call(true, "stop", name)
		write(t, file, u.changed)
		u.problem("data_left_behind", "publish", name, dir)
		if _, e := os.Stat(filepath.Join(site, "live.json")); !os.IsNotExist(e) {
			t.Fatal("started a stopped site")
		}
		host := t.TempDir()
		write(t, filepath.Join(host, "item"), "keep")
		nw.call(true, "set", name, "--data", host+":/extra")
		u.problem("data_left_behind", "set", name, "--data", host+":/different")
		nw.call(true, "set", name, "--data", "", "--drop-data", host)
		nw.call(true, "start", name)
		nw.call(true, "set", name, "--health", "/", "--who", "on", "--no-backup")
		if !slices.Equal(backups(store), ids) || !exists(filepath.Join(host, "item")) || !slices.ContainsFunc(u.state().Left, func(m DataMount) bool { return m.Host == host }) {
			t.Fatal("set lost a host folder or ignored --no-backup")
		}
		if !strings.Contains(string(fileBytes(u.live().File)), appFile(nw.Node["two"], name)) {
			t.Fatal("the running container did not get its key")
		}
		write(t, file, strings.Replace(u.raw, "touch /work/record; "+serveAfter, "exit 1", 1))
		msg := u.problem("upgrade_failed", "publish", name, dir, "--wait", "2s")
		ids = backups(store)
		if !strings.Contains(msg, "lynk site restore "+name+" --copy "+ids[len(ids)-1]) || u.live().Version != 1 || !owns(t.Context(), nw.Node["two"], u.live().ID, u.live().Target) {
			t.Fatal("failed start did not restore service and name the data copy")
		}
	})
}
