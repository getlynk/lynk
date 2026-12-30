package site

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/settings"
	"golang.org/x/sys/unix"
)

func TestDatabaseCopies(t *testing.T) {
	slow(t)
	t.Parallel()
	needImage(t, "postgres:16-alpine")
	testHelper(t)
	nw := setup(t)
	n := nw.Node["two"]
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	s := Site{Name: "demo", Kind: "stack", Service: "web", Inner: 8080, Version: 1, Port: 8500, On: "two", Stopped: time.Now(), Backup: &Backup{To: "one", Keep: 2, Dir: t.TempDir()}}
	_, err := n.Save(ctx, "test", "database", func(settings.Files) (map[string]string, error) {
		return map[string]string{"sites/demo.yaml": settings.Encode(s)}, nil
	})
	must(t, err)
	for _, m := range nw.hosts {
		t.Cleanup(func() { j := m.lock("demo"); defer j.unlock(); must(t, j.clearManaged(context.Background())) })
	}
	j := nw.hosts["two"].lock("demo")
	j.tell()
	j.unlock()
	write(t, j.path("versions", "1", "source", "index.html"), "app")
	run := func(on string, create bool) {
		t.Helper()
		dir := nw.Node[on].Data("sites", "demo", "data", "db")
		must(t, os.MkdirAll(dir, 0700))
		name := "lynk-test-" + strings.ToLower(rand.Text()[:12])
		cmd := docker.Command(ctx, n, "run", "-d", "--name", name, "--label", "lynk-test="+name, "--network", "none", "-e", "POSTGRES_HOST_AUTH_METHOD=trust", "-e", "POSTGRES_INITDB_ARGS=--no-sync", "--mount", "type=bind,src="+dir+",dst=/var/lib/postgresql/data", "postgres:16-alpine")
		must(t, cmd.Run())
		defer func() { must(t, docker.Command(context.Background(), n, "rm", "-f", name).Run()) }()
		query := func(sql string) (string, error) {
			b, e := docker.Command(ctx, n, "exec", name, "psql", "-U", "postgres", "-Atqc", sql).Output()
			return strings.TrimSpace(string(b)), e
		}
		for end := time.Now().Add(40 * time.Second); ; {
			// Wait for the final server, after the entrypoint's temporary server exits.
			if docker.Command(ctx, n, "exec", name, "sh", "-c", "grep -Eq '^postgres$' /proc/1/comm").Run() == nil {
				if out, e := query("SELECT 1"); e == nil && out == "1" {
					break
				}
			}
			if time.Now().After(end) {
				t.Fatal("database did not start")
			}
			time.Sleep(100 * time.Millisecond)
		}
		if create {
			_, e := query("CREATE TABLE lynk_rows (n integer); INSERT INTO lynk_rows VALUES (42)")
			must(t, e)
		}
		out, e := query("SELECT n FROM lynk_rows")
		must(t, e)
		if out != "42" {
			t.Fatal("row did not survive")
		}
		must(t, docker.Command(ctx, n, "stop", "--timeout", "30", name).Run())
	}
	run("two", true)
	_, err = j.backup(ctx, s)
	must(t, err)
	size, e := j.volumeSize(ctx, j.path("data"))
	must(t, e)
	if size == 0 {
		t.Fatal("missing size")
	}
	must(t, j.clearManaged(ctx))
	must(t, j.restore(ctx, s, request{}))
	run("two", false)
	nw.call(true, "move", "demo", "one")
	run("one", false)
	// The move retains a recovery copy. Clean the container-owned test data there too.
	dirs, err := os.ReadDir(n.Data("moved-sites", "demo"))
	must(t, err)
	for _, d := range dirs {
		j.dir = filepath.Join(n.Data("moved-sites", "demo"), d.Name())
		must(t, j.clearManaged(ctx))
	}
	nw.call(true, "rm", "demo", "--data")
}

func TestContainerMetadata(t *testing.T) {
	slow(t)
	t.Parallel()
	testHelper(t)
	nw := setup(t)
	ctx := t.Context()
	j := nw.hosts["two"].lock("demo")
	defer j.unlock()
	root := t.TempDir()
	dir := filepath.Join(root, "db")
	must(t, os.MkdirAll(dir, 0700))
	// The server may write inside db, but cannot rename it or read its files.
	write(t, filepath.Join(dir, "file"), "contents")
	attr := unix.Setxattr(filepath.Join(dir, "file"), "user.lynk", []byte("kept"), 0) == nil
	must(t, os.Chmod(root, 0555))
	defer func() {
		must(t, os.Chmod(root, 0700))
		must(t, j.volume(context.Background(), dir, true, nil, nil, `rm -rf -- ./* ./.lynk-before-*; chmod 755 .`))
	}()
	must(t, j.volume(ctx, dir, true, nil, nil, `ln file link; ln -s file symlink; truncate -s 16M sparse; echo contents >> sparse; mkdir closed; echo x > closed/file; chmod 500 closed; chown -R 999:999 .; chmod 700 .; chmod 600 file`))
	s := Site{Name: "demo", Kind: "stack", On: "two", Stopped: time.Now(), Data: []Folder{{Host: dir, Inside: "/db"}}, Backup: &Backup{To: "one"}}
	before, e := os.Stat(dir)
	must(t, e)
	want, e := j.volumeList(ctx, dir)
	must(t, e)
	sortEntries(want)
	_, e = j.backup(ctx, s)
	must(t, e)
	_, e = j.backup(ctx, s)
	must(t, e)
	must(t, j.volume(ctx, dir, true, nil, nil, `rm -f file symlink link sparse`))
	must(t, j.restore(ctx, s, request{}))
	after, e := os.Stat(dir)
	must(t, e)
	if !os.SameFile(before, after) {
		t.Fatal("replaced the mount")
	}
	check := func(path string) {
		t.Helper()
		got, err := j.volumeList(ctx, path)
		must(t, err)
		got = slices.DeleteFunc(got, func(v entry) bool { return strings.HasPrefix(v.Path, ".lynk-before-") })
		must(t, verifyList(want, got))
		must(t, j.volume(ctx, path, false, nil, nil, `test "$(cat file)" = contents; test "$(stat -c %u:%g:%a file)" = 999:999:600; test file -ef link; test "$(readlink symlink)" = file; test "$(stat -c %b sparse)" -lt 64`))
	}
	check(dir)
	j.tell()
	dest := s
	dest.On = "one"
	dest.Data = []Folder{{Host: t.TempDir(), Inside: "/db"}}
	defer func() {
		must(t, j.volume(context.Background(), dest.Data[0].Host, true, nil, nil, `rm -rf -- ./*; chmod 755 .`))
	}()
	target := nw.hosts["one"].lock("demo")
	defer target.unlock()
	body, e := j.stream(ctx, s, snapshot{}, true)
	must(t, e)
	defer body.Close()
	must(t, target.receive(ctx, body, dest))
	check(dest.Data[0].Host)
	if attr {
		must(t, j.volume(ctx, dir, true, nil, nil, `chmod 755 .; chmod 644 file`))
		buf := make([]byte, 16)
		n, e := unix.Getxattr(filepath.Join(dir, "file"), "user.lynk", buf)
		must(t, e)
		if string(buf[:n]) != "kept" {
			t.Fatal("xattr lost")
		}
	}
}
