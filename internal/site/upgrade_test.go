package site

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

func TestComposeKeyNeeds(t *testing.T) {
	doc := model{Services: map[string]object{
		"web":   {"environment": []any{"BARE", "FIXED=ok", "A=${A}", "B=$B", "S=${S:-unused}", "P=${P:+extra}", "D=${D-default}", "E=$$ESC", "F=$${ESCAPED}"}, "command": []any{"${A:?choose a name}", "${B?enter B}", "$LYNK_KEY", "${LYNK_URL:?}"}},
		"other": {"environment": object{"BARE_MAP": nil, "A": "${A:-word}", "B": "$B", "C": "${C}"}},
	}}
	got := keyStatus(composeKeys(doc), []string{"A"})
	want := []KeyNeed{{"A", "required", true, "choose a name"}, {"B", "required", false, "enter B"}, {"BARE", "wanted", false, ""}, {"BARE_MAP", "wanted", false, ""}, {"C", "wanted", false, ""}, {"D", "optional", false, ""}, {"P", "optional", false, ""}, {"S", "optional", false, ""}}
	if !slices.Equal(got, want) {
		t.Fatalf("wrong keys: %v", got)
	}
}
func TestEnvHistory(t *testing.T) {
	slow(t)
	nw := setup(t)
	value := rand.Text()
	for _, args := range [][]string{{"env", "demo", "A=" + value}, {"env", "demo", "A=" + value, "B=" + value, "--json"}, {"env", "demo", "--rm", "A=" + value}} {
		out := nw.call(false, args...)
		if !strings.Contains(out, "shell history") || strings.Contains(out, value) {
			t.Fatal("unsafe assignment error")
		}
	}
	if out := nw.call(false, "env", "demo", "--ask"); !strings.Contains(out, "terminal") {
		t.Fatal("read hidden input without a terminal")
	}
}
func TestDataMountChange(t *testing.T) {
	j := &job{}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "file"), "kept")
	old := DataMount{Name: "files", Folder: Folder{Host: dir, Inside: "/files"}}
	before := []DataMount{old, {Name: "empty", Folder: Folder{Host: t.TempDir(), Inside: "/empty"}}}
	u := upgrade{Mounts: []DataMount{old}}
	q := request{Name: "demo", Action: "rollback"}
	must(t, j.checkData(t.Context(), &u, before, q))
	u.Mounts[0].Inside = "/other"
	var p *cli.Problem
	if e := j.checkData(t.Context(), &u, before, q); !errors.As(e, &p) || p.Code != "data_left_behind" || len(p.Next) != 1 || !p.Next[0].Ask || !strings.Contains(e.Error(), dir) {
		t.Fatal(e)
	}
	q.DropData = []string{"files"}
	must(t, j.checkData(t.Context(), &u, before, q))
	if !slices.Equal(u.Left, []DataMount{old}) || !exists(filepath.Join(dir, "file")) {
		t.Fatal("lost the folder")
	}
	u.Mounts[0] = old
	j.st.Left = u.Left
	must(t, j.checkData(t.Context(), &u, nil, q))
	if len(u.Left) != 0 {
		t.Fatal("mounted folder still listed as left behind")
	}
}

// A volume that only the image declares is in no Compose file. A stopped or moved site must still not lose sight of it.
func TestImageVolumeOfStoppedSite(t *testing.T) {
	nw := setup(t)
	j := nw.hosts["two"].lock("demo")
	defer j.unlock()
	write(t, j.path("data", ".lynk-image", "store", "table"), "kept")
	before := j.imageFolders()
	var p *cli.Problem
	u := upgrade{Mounts: []DataMount{{Folder: Folder{Host: j.path("data", "db"), Inside: "/store"}}}}
	if e := j.checkData(t.Context(), &u, before, request{Name: "demo", Action: "publish"}); !errors.As(e, &p) || p.Code != "data_left_behind" {
		t.Fatal(e)
	}
	u.Mounts = append(u.Mounts, DataMount{Folder: Folder{Host: before[0].Host, Inside: "/store"}})
	must(t, j.checkData(t.Context(), &u, before, request{}))
	// A helper that only read the same folder may go.
	must(t, j.checkData(t.Context(), &u, []DataMount{{Folder: Folder{Host: before[0].Host, Inside: "/backup", Read: true}}}, request{}))
	j.st.Left = before
	if len(j.imageFolders()) != 0 {
		t.Fatal("asked again about a folder that was left behind on purpose")
	}
}

// An older LYNK drops what it does not know. The site must not lose its key, tools or repository over that.
func TestOlderCaller(t *testing.T) {
	nw := setup(t)
	s := Site{Name: "demo", Kind: "proxy", On: "two", To: "127.0.0.1:8090", Port: 8500, Version: 1}
	old := s
	s.Salt = "kept"
	saveFixture(t, nw.hosts["two"], s)
	j := nw.hosts["two"].lock("demo")
	defer j.unlock()
	var p *cli.Problem
	if _, e := j.run(t.Context(), request{Action: "keep", Name: "demo", Base: j.Settings().Data["sites/demo.yaml"], Spec: settings.Encode(old)}, nil); !errors.As(e, &p) || p.Code != "update_needed" {
		t.Fatal(e)
	}
}
func TestQuotedKeyIsHidden(t *testing.T) {
	nw := setup(t)
	write(t, envFile(nw.Node["two"], "demo"), "A='it\\'s hidden'\n")
	if out := redact(nw.Node["two"], "demo", "error near it's hidden here"); strings.Contains(out, "it's") {
		t.Fatal(out)
	}
}
func TestSafeUpgrade(t *testing.T) {
	slow(t)
	testHelper(t)
	nw, name, dir := startupFixture(t, "touch /work/record; "+serveAfter)
	site := nw.Node["two"].Data("sites", name)
	file := filepath.Join(dir, "compose.yaml")
	raw := strings.Replace(string(fileBytes(file)), "    ports:", `    environment: ["ALIAS=${REQUIRED:?enter a name}", "WANTED"]
    ports:`, 1)
	write(t, file, raw)
	plan := nw.call(true, "publish", name, dir, "--dry-run", "--json")
	if !strings.Contains(plan, "enter a name") || !strings.Contains(plan, "WANTED") || !strings.Contains(plan, "no backup") || exists(site) {
		t.Fatal("plan changed site or missed warnings")
	}
	problem := func(code string, args ...string) string {
		t.Helper()
		var b bytes.Buffer
		if cli.Commands(Commands()).Main(t.Context(), append(append([]string{"site"}, args...), "--json"), strings.NewReader(""), &b, io.Discard) == 0 {
			t.Fatalf("expected %s", code)
		}
		out := b.String()
		var p struct {
			Code, Error string
			Next        []cli.Next
		}
		if json.Unmarshal([]byte(out), &p) != nil || p.Code != code || len(p.Next) == 0 || code != "keys_missing" && !p.Next[0].Ask {
			t.Fatalf("expected %s, got %s", code, p.Code)
		}
		// The offered command keeps the source and options of the refused one.
		for _, a := range args {
			if (code == "data_left_behind" || code == "backup_failed") && !strings.Contains(p.Next[0].Command, a) {
				t.Fatalf("%s is missing in %s", a, p.Next[0].Command)
			}
		}
		return p.Error
	}
	problem("keys_missing", "publish", name, dir)
	state := func() State { t.Helper(); var v State; must(t, read(filepath.Join(site, "state.json"), &v)); return v }
	st := state()
	if len(st.Keys) != 2 || len(st.Steps) != 1 || exists(filepath.Join(site, "data")) {
		t.Fatal("built before checking keys")
	}
	value := rand.Text()
	var b bytes.Buffer
	if cli.Commands(Commands()).Main(t.Context(), []string{"site", "env", name, "--on", "two", "-"}, strings.NewReader("REQUIRED="+value), &b, &b) != 0 || strings.Contains(b.String(), value) {
		t.Fatal("failed to set key safely")
	}
	nw.call(true, "publish", name, dir, "--to", "one", "--copies", "1", "--before", "web:touch /work/dump")
	live := func() deployment {
		t.Helper()
		var d deployment
		must(t, read(filepath.Join(site, "live.json"), &d))
		return d
	}
	first := live()
	show := nw.call(true, "show", name, "--json")
	if strings.Contains(show, value) || !strings.Contains(show, "WANTED") || !state().Keys[0].Set {
		t.Fatal("wrong site keys")
	}
	// Simulate an older deployment with only its generated Compose file.
	st = state()
	st.Mounts = nil
	must(t, node.WriteJSON(filepath.Join(site, "state.json"), st))
	changed := strings.Replace(raw, "./work:/work", "files:/work", 1) + "\nvolumes:\n  files: {}\n"
	write(t, file, changed)
	if out := nw.call(true, "publish", name, "--dry-run"); !strings.Contains(out, "--drop-data") {
		t.Fatal(out)
	}
	problem("data_left_behind", "publish", name)
	if live().ID != first.ID || exists(filepath.Join(site, "data", "files")) || !owns(t.Context(), nw.Node["two"], first.ID, first.Target) {
		t.Fatal("refusal affected the old site")
	}
	// A failed warm pass must leave the old version serving.
	nw.call(true, "set", name, "--backup-dir", filepath.Join(t.TempDir(), "missing"))
	problem("backup_failed", "publish", name, "--drop-data", "./work")
	if live().ID != first.ID || exists(filepath.Join(site, "data", "files")) {
		t.Fatal("failed backup affected the site")
	}
	nw.call(true, "set", name, "--backup-dir", "")
	store := nw.Node["one"].Data("site-backups", name)
	// Lose the staged transfer between the two passes. The previous version
	// must come back before the caller gets the failure.
	off := delayDocker(t, "' down'", "mv "+shellName(filepath.Join(store, ".warm"))+" "+shellName(filepath.Join(store, "interrupted")))
	problem("backup_failed", "publish", name, "--drop-data", "./work")
	off()
	restored := live()
	if restored.ID == first.ID || restored.Version != 1 || !owns(t.Context(), nw.Node["two"], restored.ID, restored.Target) {
		t.Fatal("failed final pass did not restart the previous version")
	}
	nw.call(true, "backup", name)
	regular := backups(store)[0]
	starts := filepath.Join(t.TempDir(), "starts")
	off = delayDocker(t, "' up -d'", "echo started >>"+shellName(starts))
	nw.call(true, "publish", name, "--drop-data", "./work")
	off()
	if string(fileBytes(starts)) != "started\n" {
		t.Fatal("upgrade should start just the new version")
	}
	st = state()
	if len(st.Left) != 1 || st.Left[0].Name != "./work" || !exists(filepath.Join(st.Left[0].Host, "dump")) || len(st.Versions) != 2 || st.Versions[1].Copy == "" {
		t.Fatal("missing old folder, dump or copy")
	}
	id := st.Versions[1].Copy
	var snap snapshot
	must(t, readManifest(filepath.Join(store, id), &snap))
	if snap.Code != 1 || !slices.ContainsFunc(snap.Folders["data"], func(e entry) bool { return filepath.Base(e.Path) == "dump" }) {
		t.Fatal("backup did not include the final changes")
	}
	problem("data_left_behind", "rollback", name, "1")
	if out := nw.call(true, "rollback", name, "1", "--drop-data", "files"); !strings.Contains(out, id) {
		t.Fatal("rollback lost the previous copy id")
	}
	if ids := backups(store); len(ids) != 2 || !slices.Contains(ids, regular) || !slices.Contains(ids, state().Versions[0].Copy) {
		t.Fatal("upgrade displaced regular backup or lost new copy")
	}
	write(t, file, strings.Replace(raw, "touch /work/record; "+serveAfter, "exit 1", 1))
	msg := problem("upgrade_failed", "publish", name, dir, "--wait", "4s")
	ids := backups(store)
	if !strings.Contains(msg, "lynk site restore "+name+" --copy "+ids[len(ids)-1]) || live().Version != 1 || !owns(t.Context(), nw.Node["two"], live().ID, live().Target) {
		t.Fatal("failed start did not restore service and name the data copy")
	}
	nw.call(true, "stop", name)
	write(t, file, changed)
	problem("data_left_behind", "publish", name, dir)
	if _, e := os.Stat(filepath.Join(site, "live.json")); !os.IsNotExist(e) {
		t.Fatal("started a stopped site")
	}
	host := t.TempDir()
	write(t, filepath.Join(host, "item"), "keep")
	nw.call(true, "set", name, "--data", host+":/extra")
	problem("data_left_behind", "set", name, "--data", host+":/different")
	nw.call(true, "set", name, "--data", "", "--drop-data", host)
	nw.call(true, "start", name)
	nw.call(true, "set", name, "--health", "/", "--no-backup")
	if !slices.Equal(backups(store), ids) || !exists(filepath.Join(host, "item")) || !slices.ContainsFunc(state().Left, func(m DataMount) bool { return m.Host == host }) {
		t.Fatal("set lost a host folder or ignored --no-backup")
	}
	nw.call(true, "set", name, "--who", "on", "--no-backup")
	if !strings.Contains(string(fileBytes(live().File)), appFile(nw.Node["two"], name)) {
		t.Fatal("the running container did not get its key")
	}
	nw.call(true, "stop", name)
}
