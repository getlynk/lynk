package site

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/cli"
)

// Keep the real fetch flags. Only the test transport can read local paths.
func testRepo(t *testing.T) (string, func(...string) string) {
	t.Helper()
	dir, remote := t.TempDir(), t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(os.Getenv("HOME"), ".gitconfig"))
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.org"}, args...)...)
		cmd.Dir = dir
		b, err := cmd.Output()
		if err != nil {
			t.Fatal(args[0], err)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "-b", "main")
	git("init", "--bare", "-b", "main", remote)
	git("remote", "add", "origin", remote)
	prev := fetchRef
	t.Cleanup(func() { fetchRef = prev })
	fetchRef = func(cmd *exec.Cmd) error {
		cmd.Env = append(cmd.Env, "GIT_ALLOW_PROTOCOL=file")
		cmd.Args[len(cmd.Args)-2] = "file://" + remote
		return cmd.Run()
	}
	return dir, git
}

// Code from a repository runs only after somebody agreed, and what it leaves out or hides is not served.
func TestPublishRepository(t *testing.T) {
	n := setup(t)
	dir, git := testRepo(t)
	if out := n.call(false, "publish", "demo", "https://omit@example.org/shop", "--json"); strings.Contains(out, "omit") {
		t.Fatal("address in error")
	}
	write(t, filepath.Join(dir, "app/index.html"), "first")
	write(t, filepath.Join(dir, ".gitignore"), "app/private\n")
	write(t, filepath.Join(dir, "app/.dockerignore"), "cache\n")
	write(t, filepath.Join(dir, ".gitattributes"), "*.html filter=demo export-ignore\n")
	for _, path := range []string{"private", "cache", ".env", ".hidden", "private.key"} {
		write(t, filepath.Join(dir, "app", path), "omit")
	}
	git("add", "-f", ".")
	git("commit", "-m", "First page")
	git("push", "origin", "main:preview")
	marker := filepath.Join(t.TempDir(), "ran")
	git("config", "--global", "filter.demo.smudge", "touch "+marker)
	git("config", "--global", "filter.demo.clean", "touch "+marker)
	const repo = "studio/shop#preview"
	var b bytes.Buffer
	args := []string{"publish", "demo", repo, "--dir", "app", "--json"}
	code := n.main(t.Context(), nil, &b, &b, args...)
	var resp struct {
		Code string
		Next []cli.Next
		Plan Plan
	}
	must(t, json.Unmarshal(b.Bytes(), &resp))
	if code != 3 || resp.Code != "repo_not_trusted" || len(resp.Next) != 1 || !resp.Next[0].Ask || resp.Next[0].Command != "lynk site "+strings.Join(args, " ")+" --trust" || resp.Plan.Site.Repo != "studio/shop" || resp.Plan.Machine != "two" || len(All(n.Node["one"].Settings())) != 0 {
		t.Fatal("missing trust step or settings changed")
	}
	n.call(true, "publish", "demo", repo, "--dir", "app", "--trust")
	if s := n.site(); s.Repo != "studio/shop" || s.Ref != "preview" || s.SourceFolder != "" || s.SourceMachine != "" || s.Dir != "app" {
		t.Fatal("wrong repository settings")
	}
	root := n.Node["two"].Data("sites", "demo", "versions", "1", "source")
	files, err := os.ReadDir(root)
	must(t, err)
	if len(files) != 1 || string(fileBytes(filepath.Join(root, "index.html"))) != "first" || exists(marker) {
		t.Fatal("filters ran or files differ")
	}
	n.call(false, "publish", "demo", "another/shop#preview", "--dir", "app") // the trust was for the first one
	fetchRef = func(*exec.Cmd) error { return os.ErrNotExist }
	n.call(true, "move", "demo", "one") // with the code that is there
	if n.site().Repo != "studio/shop" || string(fileBytes(n.Node["one"].Data("sites", "demo", "versions", "1", "source", "index.html"))) != "first" {
		t.Fatal("lost source after a move")
	}
}

// A repository can be read before anyone trusts it, and a trusted one also serves what strangers propose.
func TestStrangeCode(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{"file:///tmp/repo", "https://example:omit@example.org/a", "https://omit@example.org/a", "ssh://git:omit@example.org/a", "https://example.org/a?token=omit", "git@host:repo?omit"} {
		if _, err := repoAddress(addr); err != badRepo {
			t.Fatal("unsafe address error")
		}
	}
	for _, addr := range []string{"studio/shop", "https://example.org/studio/shop.git", "ssh://git@example.org:2222/studio/shop.git", "git@example.org:studio/shop.git"} {
		_, err := repoAddress(addr)
		must(t, err)
	}
	for ref, want := range map[string]bool{"refs/pull/7/head": true, "pull/7/head": true, "refs/changes/1": true, "4f2a9c1d": true, "main": false, "refs/heads/main": false, "v1.2": false} {
		if strangeRef(ref, "main") != want {
			t.Error(ref)
		}
	}
	if strangeRef("4f2a9c1d", "4f2a9c1d") || !strangeRef("pull/7/head", "pull/7/head") {
		t.Error("the same commit is known, a pull request can change")
	}
	dir := t.TempDir()
	for _, second := range []string{"include: [/srv/other/compose.yaml]", "services: {web: {extends: {file: /srv/other/compose.yaml, service: db}}}"} {
		write(t, filepath.Join(dir, "compose.yaml"), "services: {web: {build: .}}\n---\n"+second+"\n")
		if checkIncludes(dir, "compose.yaml", map[string]bool{}) == nil {
			t.Error("a second document can name files outside the repository")
		}
	}
}
