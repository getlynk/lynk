package site

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/testnet"
)

// A program that is not root must be able to write to its new data folder, and find there what its image has.
func TestNewFolderComesFromImage(t *testing.T) {
	slow(t)
	if os.Getenv("LYNK_TEST_DOCKER") == "" && docker.Command(t.Context(), testnet.New(t, "probe").Node["probe"], "info").Run() != nil {
		t.Skip("needs Docker")
	}
	n := testnet.New(t, "node").Node["node"]
	dir := t.TempDir()
	write(t, filepath.Join(dir, "Dockerfile"), "FROM "+volumeImage+"\nRUN mkdir /files && echo hello >/files/first && chown -R 1234:1234 /files && chmod 750 /files\nUSER 1234\n")
	image := "lynk-test-populate:" + strings.ToLower(filepath.Base(dir))
	must(t, docker.Command(t.Context(), n, "build", "-q", "-t", image, dir).Run())
	defer docker.Command(t.Context(), n, "rmi", "-f", image).Run()
	host := filepath.Join(dir, "data", "files")
	must(t, openFolder(host))
	must(t, populate(t.Context(), n, image, "/files", host))
	in := func(command string) string {
		out, e := docker.Output(t.Context(), n, "run", "--rm", "--mount", "type=bind,src="+host+",dst=/files", image, "sh", "-c", command)
		must(t, e)
		return out
	}
	if got := in("cat /files/first; echo changed >/files/first; stat -c '%u %a' /files"); got != "hello\n1234 750" {
		t.Fatal(got)
	}
	must(t, populate(t.Context(), n, image, "/files", host)) // never again over data
	if got := in("cat /files/first"); got != "changed" {
		t.Fatal(got)
	}
	empty := filepath.Join(dir, "data", "none")
	must(t, openFolder(empty))
	must(t, populate(t.Context(), n, image, "/not/there", empty))
	docker.Command(t.Context(), n, "run", "--rm", "--mount", "type=bind,src="+dir+"/data,dst=/work", volumeImage, "rm", "-rf", "/work/files").Run()
}
