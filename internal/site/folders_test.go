package site

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/docker"

	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

func TestSharedFolders(t *testing.T) {
	t.Parallel()
	n := testnet.New(t, "one").Node["one"]
	top := t.TempDir()
	photos := filepath.Join(top, "Photos")
	must(t, os.MkdirAll(filepath.Join(photos, "2026"), 0700))
	must(t, os.Symlink(photos, filepath.Join(top, "link")))
	must(t, os.Mkdir(filepath.Join(top, "Photos-old"), 0700))
	lower := filepath.Join(top, "photos")
	try := func(first, second string, readFirst, readSecond bool) error {
		f := n.Settings()
		data := map[string]string{}
		for k, v := range f.Data {
			data[k] = v
		}
		one := Site{Name: "album", On: "one", Kind: "container", Service: "web", Inner: 80, Port: 8500, Data: []Folder{{Host: first, Inside: "/data", Read: readFirst}}}
		data["sites/album.yaml"] = settings.Encode(one)
		f.Data = data
		two := one
		two.Name, two.Port = "other", 8501
		two.Data = []Folder{{Host: second, Inside: "/data", Read: readSecond}}
		return validate(f, two)
	}
	for _, v := range [][2]string{{photos, photos}, {photos, photos + "/2026"}, {photos + "/2026", photos}, {photos, top + "/link/2026"}, {photos, photos + "/new/deep"}, {top + "/none", top + "/none/deep"}, {photos + "/new", top + "/link/new"}} {
		if try(v[0], v[1], false, false) == nil {
			t.Error("accepted", v)
		}
		must(t, try(v[0], v[1], true, false))
		must(t, try(v[0], v[1], false, true))
	}
	for _, v := range [][2]string{{photos, photos + "-old"}, {photos + "/2026", photos + "/2027"}, {top + "/none", top + "/none2"}, {top + "/none", top}} {
		if e := try(v[0], v[1], false, false); (e == nil) != (v[1] != top) {
			t.Error(v, e)
		}
	}
	_, e := os.Stat(lower)
	folds := e == nil // as on a Mac
	if refused := try(photos, lower+"/2026", false, false) != nil; refused != folds {
		t.Error("another spelling of the same folder", folds, refused)
	}
}

// The backup machine is told to stop while it writes the finished copy to disk.
func TestStoppedReceiverSaysSo(t *testing.T) {
	t.Parallel()
	nw := setup(t)
	publishFixture(t, nw, "one")
	j := nw.hosts["two"].lock("demo")
	defer j.unlock()
	body, e := j.stream(t.Context(), nw.site(), snapshot{}, false)
	must(t, e)
	b, e := io.ReadAll(body)
	must(t, e)
	store := backupStore(nw, "one")
	for range 8 {
		ctx, stop := context.WithCancel(t.Context())
		r := httptest.NewRequestWithContext(ctx, "PUT", "/site/copy/demo?keep=7", bytes.NewReader(b))
		r.SetPathValue("name", "demo")
		w, done := httptest.NewRecorder(), make(chan struct{})
		go func() { nw.hosts["one"].copy(w, r); close(done) }()
		for waiting := true; waiting; {
			select {
			case <-done:
				waiting = false
			default:
				if found, _ := filepath.Glob(filepath.Join(store, ".resume-*", "manifest.json")); len(found) > 0 {
					stop()
				}
			}
		}
		stop()
		if w.Code == http.StatusOK && len(backups(store)) == 0 {
			t.Fatal("no backup, and no error")
		}
		must(t, os.RemoveAll(store))
	}
}

func TestForeignContainerOnFolder(t *testing.T) {
	slow(t)
	t.Parallel()
	testHelper(t)
	nw := setup(t)
	data := t.TempDir()
	j, s := stackFixture(t, nw, data)
	defer j.unlock()
	must(t, j.alone(t.Context(), s))
	name := "lynk-foreign-" + filepath.Base(filepath.Dir(data))
	run := func(mode string) {
		out, e := docker.Command(t.Context(), j.Node, "run", "-d", "--rm", "--init", "--name", name, "-v", data+":/x"+mode, "--entrypoint", "sleep", volumeImage, "60").CombinedOutput()
		if e != nil {
			t.Fatal(string(out))
		}
	}
	rm := func() { docker.Command(context.Background(), j.Node, "rm", "-f", name).Run() }
	t.Cleanup(rm)
	run(":ro")
	must(t, j.alone(t.Context(), s))
	rm()
	run("")
	if e := j.alone(t.Context(), s); e == nil || !strings.Contains(e.Error(), name) {
		t.Fatal("two write to one folder", e)
	}
}
