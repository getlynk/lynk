package site

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"filippo.io/age"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

func TestRepeatPublish(t *testing.T) {
	nw := setup(t)
	dir := filepath.Join(nw.Node["one"].Home, "app")
	write(t, filepath.Join(dir, "index.html"), "first")
	nw.call(true, "publish", "demo", "~/app", "--to", "one", "--backup-dir", "~/copies", "--data", "~/stuff:/files")
	s := nw.site()
	if s.Backup.Dir != filepath.Join(nw.Node["one"].Home, "copies") || s.Data[0].Host != filepath.Join(nw.Node["two"].Home, "stuff") {
		t.Fatal("wrong home")
	}
	write(t, filepath.Join(dir, "index.html"), "second")
	t.Setenv("LYNK_HOME", nw.Node["two"].Home)
	nw.call(true, "publish", "demo", "--dry-run")
	nw.call(true, "publish", "demo")
	if nw.site().Version != 2 || string(fileBytes(nw.Node["two"].Data("sites", "demo", "versions", "2", "source", "index.html"))) != "second" {
		t.Fatal("wrong source")
	}
	must(t, os.RemoveAll(dir))
	if !strings.Contains(nw.call(false, "publish", "demo"), "FOLDER") {
		t.Fatal("no recovery advice")
	}
	if !strings.Contains(nw.call(true, "rm", "demo", "--data"), "managed data") {
		t.Fatal("missing removal summary")
	}
}
func TestDetailsAndKeys(t *testing.T) {
	nw := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "test")
	nw.call(true, "publish", "demo", dir, "--to", "one")
	value := rand.Text()
	var b bytes.Buffer
	for _, body := range []string{"A=" + value + "\nB=" + value, "C=" + value} {
		if cli.Commands(Commands()).Main(t.Context(), []string{"site", "env", "demo", "-"}, strings.NewReader(body), &b, &b) != 0 || strings.Contains(b.String(), value) {
			t.Fatal("env write")
		}
	}
	if out := nw.call(true, "env", "demo", "--rm", "B", "--rm", "C"); strings.TrimSpace(out) != "A" {
		t.Fatal("wrong remaining names")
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

// The forms of the page send these, also with empty fields.
func TestPageForms(t *testing.T) {
	nw := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "ok")
	nw.call(true, "publish", "demo", dir)
	settings := []string{"set", "demo", "--health", "", "--service", "", "--host", ""}
	nw.call(true, append(settings, "--data", "/srv/a:/a", "--data", "/srv/b:/b:ro", "--wait-for", "/")...)
	if s := nw.site(); len(s.Data) != 2 || !s.Data[1].Read || len(s.WaitFor) != 1 {
		t.Fatal("wrong folders", s.Data, s.WaitFor)
	}
	nw.call(true, append(settings, "--data", "", "--wait-for", "")...)
	backup := []string{"set", "demo", "--to", "one", "--copies", "5", "--when", "0 3 * * *", "--backup-dir", "", "--before", ""}
	nw.call(true, append(backup, "--exclude", "cache")...)
	if s := nw.site(); len(s.Data)+len(s.WaitFor) != 0 || s.Backup.Keep != 5 || len(s.Backup.Exclude) != 1 {
		t.Fatal("did not clear the folders or set the backup")
	}
	nw.call(true, append(backup, "--exclude", "")...)
	if len(nw.site().Backup.Exclude) != 0 {
		t.Fatal("did not clear the exclusions")
	}
}

func TestDomainQuestions(t *testing.T) {
	nw := setup(t)
	if !strings.Contains(nw.call(false, "domain", "example.org"), "--gateway") {
		t.Fatal("no advice")
	}
	g := settings.Network{Hub: "one"}
	var b bytes.Buffer
	must(t, promptDomain(&cli.Ctx{In: strings.NewReader("port\n\n"), Log: &b}, &g))
	if g.Route != "port" || g.Gateway != "one" {
		t.Fatal("wrong default")
	}
}

func TestGone(t *testing.T) {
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
	testHelper(t)
	nw := setup(t)
	j := nw.hosts["two"].lock("demo")
	defer j.unlock()
	host := t.TempDir()
	child := filepath.Join(host, "sub", "logs")
	write(t, filepath.Join(child, "file"), "old")
	write(t, filepath.Join(host, "photo"), "photo")
	s := Site{Name: "demo", Kind: "stack", On: "two", Stopped: time.Now(), Backup: &Backup{To: "one"}, Data: []Folder{{Host: host, Inside: "/files"}, {Host: host, Inside: "/again"}, {Host: child, Inside: "/logs"}}}
	_, e := j.backup(t.Context(), s)
	must(t, e)
	write(t, filepath.Join(child, "file"), "new")
	write(t, filepath.Join(host, "recent"), "latest")
	must(t, j.restore(t.Context(), s, request{}))
	if len(j.st.Before) != 2 || string(fileBytes(filepath.Join(child, "file"))) != "old" || !exists(filepath.Join(j.st.Before[0], "old", "recent")) || string(fileBytes(filepath.Join(j.st.Before[1], "old", "file"))) != "new" {
		t.Fatal("incomplete restore")
	}
	must(t, j.cleanBefore(t.Context(), s))
	if !exists(filepath.Join(host, "photo")) || len(j.st.Before) > 0 {
		t.Fatal("wrong cleanup")
	}
}

func TestLargeRecovery(t *testing.T) {
	slow(t)
	if os.Getenv("LYNK_TEST_LARGE") == "" {
		t.Skip("set LYNK_TEST_LARGE to exercise sparse files")
	}
	testHelper(t)
	nw := setup(t)
	ctx := t.Context()
	j := nw.hosts["two"].lock("large")
	defer j.unlock()
	host := t.TempDir()
	s := Site{Name: "large", Kind: "stack", On: "two", Stopped: time.Now(), Backup: &Backup{To: "one"}, Data: []Folder{{Host: host, Inside: "/shared"}}}
	for i := range 2000 {
		must(t, os.WriteFile(filepath.Join(host, fmt.Sprintf("file%05d", i)), []byte("data"), 0600))
	}
	for i := range 3 {
		path := filepath.Join(host, fmt.Sprintf("sparse%d", i))
		write(t, path, "start")
		must(t, os.Truncate(path, 2<<30))
	}
	j.tell()
	defer func() { must(t, j.cleanBefore(context.Background(), s)) }()
	body, e := j.stream(ctx, s, snapshot{}, false)
	must(t, e)
	partial := nw.Node["one"].Data("site-backups", s.Name, ".resume-cut")
	must(t, os.MkdirAll(partial, 0700))
	killReceiver(t, j, s, "backup", partial, body)
	body.Close()
	done, ok := resumed(partial)
	if !ok || len(done.Folders["host0"]) < 100 {
		t.Fatal("lost completed records")
	}
	t.Log("reusable records", len(done.Folders["host0"]))
	before, e := os.Stat(recordPath(filepath.Join(partial, "host0"), "", "file00000"))
	must(t, e)
	_, e = j.backup(ctx, s)
	must(t, e)
	store := filepath.Dir(partial)
	after, e := os.Stat(recordPath(filepath.Join(store, backups(store)[0], "host0"), "", "file00000"))
	must(t, e)
	if !os.SameFile(before, after) {
		t.Fatal("retransmitted completed record")
	}
	write(t, filepath.Join(host, "new"), "recent")
	body, e = j.stream(ctx, s, snapshot{}, false)
	must(t, e)
	killReceiver(t, j, s, "restore", t.TempDir(), body)
	body.Close()
	must(t, j.undoRestore(ctx, s))
	if !exists(filepath.Join(host, "new")) {
		t.Fatal("failed restore undo")
	}
	must(t, j.restore(ctx, s, request{}))
	if !exists(filepath.Join(j.st.Before[len(j.st.Before)-1], "old", "new")) {
		t.Fatal("lost newer file")
	}
	target := nw.hosts["one"].lock("large")
	defer target.unlock()
	dest := s
	dest.On = "one"
	dest.Data = []Folder{{Host: t.TempDir(), Inside: "/shared"}}
	for _, cut := range []bool{true, false} {
		stream, e := j.stream(ctx, s, snapshot{}, true)
		must(t, e)
		if cut {
			killReceiver(t, target, dest, "move", t.TempDir(), stream)
			stream.Close()
			must(t, target.undoRestore(ctx, dest))
			must(t, target.cleanBefore(ctx, dest))
			must(t, os.Remove(target.path("state.json")))
			if exists(filepath.Join(dest.Data[0].Host, "file00000")) {
				t.Fatal("mixed move")
			}
		} else {
			e = target.receive(ctx, stream, dest)
			stream.Close()
			must(t, e)
		}
	}
	stat, e := os.Stat(filepath.Join(dest.Data[0].Host, "sparse2"))
	must(t, e)
	if stat.Size() != 2<<30 {
		t.Fatal("wrong size")
	}
}

func TestTokenInput(t *testing.T) {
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
	code := cli.Commands(Commands()).Main(t.Context(), []string{"site", "domain", "example.org", "--route", "tunnel", "--gateway", "one", "--token-file", "-", "--json"}, strings.NewReader(value), &b, io.Discard)
	var result struct {
		DNS   []dnsRecord
		Ports []int
	}
	if code != 3 || strings.Contains(b.String(), value) || json.Unmarshal(b.Bytes(), &result) != nil || len(result.DNS) != 1 || result.Ports == nil {
		t.Fatal("wrong domain output")
	}
}
func TestMoveRetry(t *testing.T) {
	nw := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "ok")
	nw.call(true, "publish", "demo", dir)
	file := nw.Node["two"].Data("sites", "demo", "data", "photo")
	write(t, file, "keep")
	must(t, os.Chmod(file, 0))
	if _, err := os.ReadFile(file); err == nil {
		t.Skip("can read files without permission")
	}
	nw.call(false, "move", "demo", "one")
	must(t, os.Chmod(file, 0600))
	nw.call(true, "move", "demo", "one")
	if string(fileBytes(nw.Node["one"].Data("sites", "demo", "data", "photo"))) != "keep" {
		t.Fatal("lost source")
	}
}
func TestDockerConfirm(t *testing.T) {
	nw := setup(t)
	n := nw.Node["one"]
	dir := t.TempDir()
	bin := filepath.Join(dir, "docker")
	write(t, bin, "#!/bin/sh\necho check >> "+dir+"/count\necho '{\"80/tcp\":[{\"HostIp\":\"127.0.0.1\",\"HostPort\":\"9876\"}]}'\n")
	must(t, os.Chmod(bin, 0700))
	t.Setenv("PATH", dir)
	h := route{Home: n.Home, ID: strings.Repeat("a", 64), Target: "http://127.0.0.1:9876"}
	var wg sync.WaitGroup
	for range 30 {
		wg.Go(func() {
			if !h.confirm(t.Context()) {
				t.Error("rejected")
			}
		})
	}
	wg.Wait()
	if string(fileBytes(filepath.Join(dir, "count"))) != "check\n" {
		t.Fatal("repeated inspect")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, known := ownership(ctx, n, h.ID, h.Target); known {
		t.Fatal("timeout counted as failure")
	}
}
func TestReconcileOffline(t *testing.T) {
	nw := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "ok")
	nw.call(true, "publish", "demo", dir)
	m := nw.hosts["two"]
	nw.Wait("settings", func() bool { _, e := Get(m.Settings(), "demo"); return e == nil })
	j := m.lock("demo")
	defer j.unlock()
	nw.Stop("one")
	j.st.Cert = time.Now().AddDate(1, 0, 0)
	j.live = deployment{}
	j.inspect(t.Context(), Site{})
	if j.st.State != "live" || exists(j.path(journal)) {
		t.Fatal("offline restart failed")
	}
}

func TestBadSideAndRemoval(t *testing.T) {
	nw := setup(t)
	m := nw.hosts["one"]
	s := Site{Name: "demo", On: "one", Kind: "stack", Port: 8500, Inner: 80, Service: "web", Version: 1}
	_, e := m.Save(t.Context(), "test", "site", func(settings.Files) (map[string]string, error) {
		return map[string]string{"sites/demo.yaml": settings.Encode(s)}, nil
	})
	must(t, e)
	j := m.lock("demo")
	j.live = deployment{Slot: "v1", Version: 1, ID: strings.Repeat("a", 64), File: j.path("runs", "v1", "compose.json"), Target: "http://127.0.0.1:9876"}
	write(t, j.live.File, "{}")
	must(t, node.WriteJSON(j.path("live.json"), j.live))
	dir := t.TempDir()
	bin := filepath.Join(dir, "docker")
	write(t, bin, `#!/bin/sh
 case "$*" in
 inspect*) echo '{"80/tcp":[{"HostIp":"127.0.0.1","HostPort":"9876"}]}' ;;
 *config*) echo web-v1;echo side-v1 ;;
 *ps*) echo '{"Service":"web-v1","State":"running"}';echo '{"Service":"side-v1","State":"running","Health":"unhealthy"}' ;;
 *) exit 1 ;;
 esac
`)
	must(t, os.Chmod(bin, 0700))
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	for i := 1; i < 3; i++ {
		j.inspect(t.Context(), s)
		if j.st.SideFailures != i || j.st.Attempts != 0 || j.live.Slot != "v1" {
			t.Fatal("premature redeploy")
		}
	}
	j.unlock()
	nw.call(false, "rm", "demo")
	if nw.site().Stopped.IsZero() || !exists(j.path("live.json")) {
		t.Fatal("forgot a running service")
	}
	write(t, bin, "#!/bin/sh\nexit 0\n")
	must(t, os.Chmod(bin, 0700))
	nw.call(true, "rm", "demo")
	if len(All(m.Settings())) != 0 {
		t.Fatal("remove retry failed")
	}
}
func TestFailedRestoreRollsBack(t *testing.T) {
	slow(t)
	testHelper(t)
	nw := setup(t)
	j := nw.hosts["two"].lock("demo")
	defer j.unlock()
	path := t.TempDir()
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
func TestReturningHost(t *testing.T) {
	nw := setup(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "ok")
	nw.call(true, "publish", "demo", dir, "--on", "one")
	m := nw.hosts["one"]
	write(t, m.Data("sites", "demo", "data", "photo"), "photo")
	nw.call(true, "rm", "demo", "--gone")
	m.stopMoved(t.Context())
	if exists(m.Data("sites", "demo", "live.json")) || !exists(m.Data("sites", "demo", "data", "photo")) {
		t.Fatal("returning site was not stopped safely")
	}
}

func killReceiver(t *testing.T, j *job, s Site, op, dir string, body io.Reader) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCopyWorker$")
	b, e := json.Marshal(s)
	must(t, e)
	cmd.Env = append(os.Environ(), "LYNK_TEST_COPY="+op, "LYNK_TEST_SPEC="+string(b), "LYNK_TEST_STAGE="+dir, "LYNK_HOME="+j.Home)
	cmd.Stdin = body
	if e := cmd.Run(); e == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != -1 {
		t.Fatal("worker did not die at checkpoint", e)
	}
}

type killAtEnd struct{ io.Reader }

func (r killAtEnd) Read(b []byte) (int, error) {
	n, e := r.Reader.Read(b)
	if e == io.EOF {
		killWorker()
	}
	return n, e
}
func killWorker() { p, _ := os.FindProcess(os.Getpid()); _ = p.Kill() }
func TestCopyWorker(t *testing.T) {
	op := os.Getenv("LYNK_TEST_COPY")
	if op == "" {
		return
	}
	var s Site
	must(t, json.Unmarshal([]byte(os.Getenv("LYNK_TEST_SPEC")), &s))
	dir := os.Getenv("LYNK_TEST_STAGE")
	if op == "backup" {
		_, e := receiveSnapshot(killAtEnd{io.LimitReader(os.Stdin, 2<<20)}, dir, "", snapshot{}, false, false)
		t.Fatal("backup worker returned", e)
	}
	helperPrefix = "lynk-test-"
	if image := os.Getenv("LYNK_TEST_DATA_IMAGE"); image != "" {
		volumeImage = image
	}
	n, e := node.Open()
	must(t, e)
	m := manager{Daemon: node.NewDaemon(n), told: Told{}, afterSwap: func(i int) error {
		cut, _ := strconv.Atoi(os.Getenv("LYNK_KILL_INDEX"))
		if i == cut {
			killWorker()
		}
		return nil
	}}
	j := m.lock(s.Name)
	t.Fatal("worker returned", j.receiveData(t.Context(), s, os.Stdin, dir, op == "move"))
}
