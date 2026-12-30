package site

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/settings"
)

func TestDataMountChange(t *testing.T) {
	t.Parallel()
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
	// A restore gives each folder its own data, also when two have one name inside.
	A, B, C := Folder{Host: "/a", Inside: "/shared"}, Folder{Host: "/b", Inside: "/shared"}, Folder{Host: "/c", Inside: "/shared"}
	got, e := inOrder([]Folder{B, C}, []Folder{A, B}) // /a became /c
	if e != nil || !slices.Equal(got, []Folder{C, B}) {
		t.Fatal(got, e)
	}
	if _, e = inOrder([]Folder{A, B, C}, []Folder{A, B}); e == nil {
		t.Fatal("a folder without a backup")
	}
}

// A volume that only the image declares is in no Compose file. A stopped or moved site must still not lose sight of it.
func TestImageVolumeOfStoppedSite(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	nw := setup(t)
	write(t, envFile(nw.Node["two"], "demo"), "A='it\\'s hidden'\n")
	if out := redact(nw.Node["two"], "demo", "error near it's hidden here"); strings.Contains(out, "it's") {
		t.Fatal(out)
	}
}
