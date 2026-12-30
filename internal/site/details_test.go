package site

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"filippo.io/age"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
)

func TestDetailsAndKeys(t *testing.T) {
	t.Parallel()
	nw := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "test")
	nw.call(true, "publish", "demo", dir, "--to", "one")
	value := rand.Text()
	var b bytes.Buffer
	for _, body := range []string{"A=" + value + "\nB=" + value, "C=" + value} {
		if nw.main(t.Context(), strings.NewReader(body), &b, &b, "env", "demo", "-") != 0 || strings.Contains(b.String(), value) {
			t.Fatal("env write")
		}
	}
	if out := nw.call(true, "env", "demo", "--rm", "B", "--rm", "C"); strings.TrimSpace(out) != "A" {
		t.Fatal("wrong remaining names")
	}
	if out := nw.call(false, "env", "demo", "A="+value); !strings.Contains(out, "shell history") || strings.Contains(out, value) {
		t.Fatal("unsafe assignment error")
	}
	write(t, nw.Node["two"].Data("sites", "demo", "data", "notes"), "abc")
	nw.call(true, "backup", "demo")
	out := nw.call(true, "show", "demo", "--json")
	var info struct {
		Files   map[string]string
		Backups []copyInfo
	}
	if json.Unmarshal([]byte(out), &info) != nil || !json.Valid([]byte(info.Files["gateway.json"])) || len(info.Backups) != 1 || info.Backups[0].Size != 3 || strings.Contains(out, value) {
		t.Fatal("bad details")
	}
	doc := object{"services": object{"web": object{"environment": object{"KEY": value}}}}
	maskConfig(doc)
	data, _ := json.Marshal(doc)
	if bytes.Contains(data, []byte(value)) || !bytes.Contains(data, []byte("KEY")) {
		t.Fatal("env in compose")
	}
}

func TestGone(t *testing.T) {
	t.Parallel()
	nw := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "ok")
	nw.call(true, "publish", "demo", dir)
	write(t, nw.Node["two"].Data("sites", "demo", "data", "file"), "photo")
	id, e := age.GenerateX25519Identity()
	must(t, e)
	for _, n := range nw.Node {
		n.Vault = id.String()
	}
	const secret = "synthetic-key"
	write(t, nw.Node["two"].Data("sites", "demo", "env"), "A="+secret+"\n")
	nw.call(true, "backup", "demo", "--to", "one")
	_ = filepath.WalkDir(nw.Node["one"].Data("site-backups"), func(p string, d os.DirEntry, _ error) error {
		if !d.IsDir() && strings.Contains(string(fileBytes(p)), secret) {
			t.Error("readable key in a backup")
		}
		return nil
	})
	write(t, nw.Node["two"].Data("sites", "demo", "data", "file"), "newer photo")
	nw.call(false, "move", "demo", "one", "--gone") // "two" answers and has the newer data
	nw.Stop("two")
	nw.call(true, "move", "demo", "one", "--gone")
	if nw.site().On != "one" || string(fileBytes(nw.Node["one"].Data("sites", "demo", "data", "file"))) != "photo" {
		t.Fatal("missing recovered site")
	}
	if string(fileBytes(nw.Node["one"].Data("sites", "demo", "env"))) != "A="+secret+"\n" {
		t.Fatal("the keys did not come with the backup")
	}
	old := nw.Node["one"].Data("moved-sites", "demo", time.Now().Add(-40*24*time.Hour).UTC().Format(stamp))
	recent := nw.Node["one"].Data("failed-moves", "demo", time.Now().UTC().Format(stamp))
	write(t, filepath.Join(old, "file"), "old")
	write(t, filepath.Join(recent, "file"), "recent")
	nw.hosts["one"].cleanPartials()
	if !exists(old) || !exists(recent) {
		t.Fatal("wrong copies discarded")
	}
	nw.call(true, "rm", "demo", "--gone")
	if len(All(nw.Node["one"].Settings())) != 0 {
		t.Fatal("forgotten site still listed")
	}
}

func TestRestoreKeepsNewer(t *testing.T) {
	slow(t)
	t.Parallel()
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	child, media := filepath.Join(host, "sub", "logs"), filepath.Join(host, "media")
	direct(t, host, child, media)
	write(t, filepath.Join(child, "file"), "old")
	write(t, filepath.Join(host, "photo"), "photo")
	write(t, filepath.Join(media, "film"), "only copy")
	j, s := stackFixture(t, nw, host, host, child, media)
	defer j.unlock()
	s.Backup.Exclude = []string{media}
	_, e := j.backup(t.Context(), s)
	must(t, e)
	write(t, filepath.Join(child, "file"), "new")
	write(t, filepath.Join(host, "recent"), "latest")
	must(t, j.restore(t.Context(), s, request{}))
	if len(j.st.Before) != 2 || string(fileBytes(filepath.Join(child, "file"))) != "old" || !exists(filepath.Join(j.st.Before[0], "old", "recent")) || string(fileBytes(filepath.Join(j.st.Before[1], "old", "file"))) != "new" {
		t.Fatal("incomplete restore")
	}
	if !exists(filepath.Join(media, "film")) {
		t.Error("the restore took away a folder that is not in the backup")
	}
	must(t, j.cleanBefore(t.Context(), s))
	if !exists(filepath.Join(host, "photo")) || len(j.st.Before) > 0 {
		t.Fatal("wrong cleanup")
	}
	if len(findCopies(host, "film")) == 0 {
		t.Fatal("LOST: clean deleted the only copy")
	}
}

func TestTokenInput(t *testing.T) {
	t.Parallel()
	nw := setup(t)
	value := rand.Text()
	nw.hosts["one"].Mux.HandleFunc("POST /site/domain", func(w http.ResponseWriter, r *http.Request) {
		b, e := io.ReadAll(r.Body)
		if e != nil || string(b) != value {
			t.Error("missing input")
		}
		node.Reply(w, domainCheck{Problem: "test stop", DNS: []dnsRecord{{"*.example.org", "CNAME", "test.invalid"}}, Ports: []int{}})
	})
	var b bytes.Buffer
	code := nw.main(t.Context(), strings.NewReader(value), &b, io.Discard, "domain", "example.org", "--route", "tunnel", "--gateway", "one", "--token-file", "-", "--json")
	var result struct {
		DNS   []dnsRecord
		Ports []int
	}
	if code != 3 || strings.Contains(b.String(), value) || json.Unmarshal(b.Bytes(), &result) != nil || len(result.DNS) != 1 || result.Ports == nil {
		t.Fatal("wrong domain output")
	}
}

func TestFailedRestoreRollsBack(t *testing.T) {
	slow(t)
	t.Parallel()
	testHelper(t)
	nw := setup(t)
	j := nw.hosts["two"].lock("demo")
	defer j.unlock()
	path := t.TempDir()
	direct(t, path)
	s := Site{Name: "demo", On: "two", Kind: "stack", Version: 1, Compose: "missing.yaml", Service: "web", Inner: 80, Stopped: time.Now(), Data: []Folder{{Host: path, Inside: "/data"}}, Backup: &Backup{To: "one"}}
	write(t, filepath.Join(path, "file"), "old")
	_, err := j.backup(t.Context(), s)
	must(t, err)
	write(t, filepath.Join(path, "file"), "recent")
	s.Stopped = time.Time{}
	defer func() { must(t, j.cleanBefore(context.Background(), s)) }()
	err = j.restore(t.Context(), s, request{Action: "restore"})
	if err == nil || !strings.Contains(err.Error(), "previous data back") || string(fileBytes(filepath.Join(path, "file"))) != "recent" || exists(j.path(journal)) {
		t.Fatal("failed to undo restore", err)
	}
}
