package site

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
)

// After a crash Docker may still be removing the helper by itself. That is not
// a failure, but nothing may go on before the helper is really gone.
func TestWaitHelperBeingRemoved(t *testing.T) {
	d := t.TempDir()
	left := filepath.Join(d, "left")
	fake := `#!/bin/sh
case $1 in
ps) test ! -s "$LEFT" || echo d6c0dcc6 ;;
rm) echo "Error response from daemon: $SAYS" >&2; exit 1 ;;
esac
`
	must(t, os.WriteFile(filepath.Join(d, "docker"), []byte(fake), 0700))
	t.Setenv("PATH", d+":"+os.Getenv("PATH"))
	t.Setenv("LEFT", left)
	j := &job{manager: &manager{Daemon: node.NewDaemon(&node.Node{Home: d})}}
	must(t, os.WriteFile(left, []byte("yes"), 0600))

	t.Setenv("SAYS", "removal of container d6c0dcc6 is already in progress")
	gone := make(chan time.Time, 1)
	go func() {
		time.Sleep(400 * time.Millisecond)
		gone <- time.Now()
		_ = os.Remove(left)
	}()
	must(t, j.waitHelper(t.Context(), helperPrefix+"x"))
	select {
	case <-gone:
	default:
		t.Fatal("went on while the helper was still there")
	}

	must(t, os.WriteFile(left, []byte("yes"), 0600))
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if e := j.waitHelper(ctx, helperPrefix+"x"); e == nil {
		t.Fatal("a helper that stays must stop the operation")
	}
	t.Setenv("SAYS", "permission denied")
	if e := j.waitHelper(t.Context(), helperPrefix+"x"); e == nil || !strings.Contains(e.Error(), "permission denied") {
		t.Fatal(e)
	}
}

func delayDocker(t *testing.T, match, do string) (off func()) {
	t.Helper()
	real, e := exec.LookPath("docker")
	must(t, e)
	bin := t.TempDir()
	write(t, filepath.Join(bin, "docker"), fmt.Sprintf("#!/bin/bash\ncase \"$*\" in *%s*) %s;; esac\nexec %s \"$@\"\n", match, do, real))
	must(t, os.Chmod(filepath.Join(bin, "docker"), 0700))
	path := os.Getenv("PATH")
	t.Setenv("PATH", bin+":"+path)
	return func() { t.Setenv("PATH", path) }
}

func TestRecoveryUndoParentOwner(t *testing.T) {
	testHelper(t)
	nw := setup(t)
	host := t.TempDir()
	child := filepath.Join(host, "app", "cache")
	j, _ := stackFixture(t, nw, host, child)
	defer j.unlock()
	must(t, j.volume(t.Context(), host, true, nil, nil, `mkdir -p app/cache; for i in 1 2 3 4; do echo x > app/f$i; done; chown -R 999:999 app; chmod 750 app`))
	dirs := []string{host, child}
	stage := ".lynk-before-20260101T000000.000000000Z"
	must(t, j.volume(t.Context(), host, true, nil, nil, `mkdir -p "$1/new" "$1/old"`, "x", stage))
	cut := "n=0; mv(){ n=$((n+1)); test $n -gt 3 && exit 137; command mv \"$@\"; }\n" + swapScript
	t.Log(j.volume(t.Context(), host, true, strings.NewReader(""), nil, stageArgs(cut, stage, host, dirs, false)...) != nil)
	must(t, j.volume(t.Context(), host, true, nil, nil, stageArgs("test -d \"$1/old\" || exit 0\n"+undoScript, stage, host, dirs, false)...))
	var b bytes.Buffer
	must(t, j.volume(t.Context(), host, false, nil, &b, `stat -c '%u:%g %a' app; ls app`))
	if !strings.HasPrefix(b.String(), "999:999 750") {
		t.Fatal("after the undo the app cannot write to its folder. It was 999:999 750 and is", b.String())
	}
}

func TestRecoveryLateHelper(t *testing.T) {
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
	mark := filepath.Join(t.TempDir(), "mark")
	tmp, e := os.MkdirTemp(j.dir, ".restore-")
	must(t, e)
	spec, e := json.Marshal(s)
	must(t, e)
	off := delayDocker(t, "root.tmp", "touch "+mark+"; sleep 6") // a busy Docker, longer than systemd's RestartSec=4
	cmd := exec.Command(os.Args[0], "-test.run=^TestCopyWorker$")
	cmd.Env = append(os.Environ(), "LYNK_TEST_COPY=restore", "LYNK_TEST_SPEC="+string(spec), "LYNK_TEST_STAGE="+tmp, "LYNK_HOME="+j.Home)
	off()
	in, e := cmd.StdinPipe()
	must(t, e)
	must(t, cmd.Start())
	go func() { _, _ = io.Copy(in, res.Body); in.Close() }()
	for i := 0; !exists(mark); i++ {
		if i > 600 {
			t.Fatal("no swap")
		}
		time.Sleep(50 * time.Millisecond)
	}
	must(t, cmd.Process.Kill())
	_ = cmd.Wait()
	j.unlock()
	j = nw.hosts["two"].lock("demo")
	defer j.unlock()
	t.Log("journal after the kill:", j.record().Step, "helper:", j.record().Helper != "")
	must(t, j.undoRestore(t.Context(), s))
	t.Log("recovered. journal:", exists(j.path(journal)), "photo:", string(fileBytes(filepath.Join(host, "photo"))))
	time.Sleep(10 * time.Second)
	if got := string(fileBytes(filepath.Join(host, "photo"))); got != "current" {
		t.Fatalf("the helper swapped after recovery had finished: photo is %q, journal: %v, copies LYNK lists: %d", got, exists(j.path(journal)), len(j.st.Before))
	}
}
