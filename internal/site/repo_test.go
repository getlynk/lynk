package site

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/settings"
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

func TestPublishRepository(t *testing.T) {
	slow(t)
	n := setup(t)
	dir, git := testRepo(t)
	t.Chdir(dir)
	write(t, filepath.Join(dir, "studio/shop/index.html"), "local")
	if out := n.call(true, "publish", "demo", "./studio/shop", "--dry-run"); !strings.Contains(out, "Folder ") {
		t.Fatal("missed explicit folder")
	}
	n.call(false, "publish", "demo", "studio/shop", "--dir", "../other")
	if out := n.call(false, "publish", "demo", "studio/shop#missing"); !strings.Contains(out, "gh auth setup-git") || !strings.Contains(out, "two") {
		t.Fatal("missing Git access advice")
	}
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
	first := git("rev-parse", "HEAD")
	marker := filepath.Join(t.TempDir(), "ran")
	git("config", "--global", "filter.demo.smudge", "touch "+marker)
	git("config", "--global", "filter.demo.clean", "touch "+marker)
	const repo = "studio/shop#preview"
	var b bytes.Buffer
	args := []string{"site", "publish", "demo", repo, "--dir", "app", "--json"}
	code := cli.Commands(Commands()).Main(t.Context(), args, nil, &b, &b)
	var resp struct {
		Code string
		Next []cli.Next
		Plan Plan
	}
	must(t, json.Unmarshal(b.Bytes(), &resp))
	if code != 3 || resp.Code != "repo_not_trusted" || len(resp.Next) != 1 || !resp.Next[0].Ask || resp.Next[0].Command != "lynk "+strings.Join(args, " ")+" --trust" || resp.Plan.Site.Repo != "studio/shop" || resp.Plan.Machine != "two" || len(All(n.Node["one"].Settings())) != 0 {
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
	out := n.call(true, "show", "demo", "--json")
	if !strings.Contains(out, first) || !strings.Contains(out, "preview "+first[:10]+" First page") {
		t.Fatal("missing source in show")
	}
	t.Setenv("LYNK_HOME", n.Node["two"].Home)
	if !strings.Contains(n.call(true, "publish", "demo"), "Already live") || n.site().Version != 1 {
		t.Fatal("published twice")
	}
	n.call(true, "publish", "demo", "--keep")
	if n.site().Version != 2 || !n.site().Until.IsZero() {
		t.Fatal("skipped settings change")
	}
	git("config", "--global", "--unset", "filter.demo.clean")
	write(t, filepath.Join(dir, "app/index.html"), "second")
	git("commit", "-am", "New page")
	git("push", "origin", "main:preview")
	n.call(true, "publish", "demo")
	if n.site().Version != 3 || string(fileBytes(n.Node["two"].Data("sites", "demo", "versions", "3", "source", "index.html"))) != "second" {
		t.Fatal("did not get new commit")
	}
	n.call(true, "rollback", "demo", "1")
	n.call(true, "publish", "demo")
	if n.site().Version != 4 {
		t.Fatal("compared against newest saved version instead of live version")
	}
	n.call(false, "publish", "demo", "another/shop#preview", "--dir", "app")
	n.call(true, "publish", "demo", filepath.Join(dir, "app"))
	if s := n.site(); s.Repo != "" || s.Ref != "" || s.SourceMachine != "two" {
		t.Fatal("kept repository after switching to a folder")
	}
	_, err = n.Node["one"].Save(t.Context(), "test", "project", func(settings.Files) (map[string]string, error) {
		return map[string]string{"projects/shop.yaml": "repo: git@github.com:studio/shop.git\n"}, nil
	})
	must(t, err)
	n.call(true, "publish", "demo", repo, "--dir", "app")
	if s := n.site(); s.Repo != "studio/shop" || s.SourceFolder != "" {
		t.Fatal("kept folder after switching to a project repository")
	}
	fetchRef = func(*exec.Cmd) error { return os.ErrNotExist }
	n.call(true, "backup", "demo", "--to", "one")
	n.call(true, "restore", "demo")
	n.call(true, "move", "demo", "one")
	var live deployment
	must(t, read(n.Node["one"].Data("sites", "demo", "live.json"), &live))
	if n.site().Repo != "studio/shop" || string(fileBytes(filepath.Join(live.Root, "index.html"))) != "second" {
		t.Fatal("lost source after restore or move")
	}
}

func TestRepoFiles(t *testing.T) {
	dir, git := testRepo(t)
	for _, kind := range []string{"Dockerfile", "compose.yaml", "Git LFS", "symbolic links", "submodules"} {
		switch kind {
		case "Dockerfile":
			write(t, filepath.Join(dir, kind), "FROM scratch\nEXPOSE 3000\n")
		case "compose.yaml":
			write(t, filepath.Join(dir, kind), "services:\n  web:\n    image: demo\n    expose: [3000]\n")
		case "Git LFS":
			write(t, filepath.Join(dir, "large"), "version https://git-lfs.github.com/spec/v1\n")
		case "symbolic links":
			git("rm", "large")
			must(t, os.Symlink("../outside", filepath.Join(dir, ".dockerignore")))
		case "submodules":
			git("rm", ".dockerignore")
		}
		git("add", ".")
		if kind == "submodules" {
			git("update-index", "--add", "--cacheinfo", "160000,"+git("rev-parse", "HEAD")+",other")
		}
		git("commit", "-m", kind)
		git("push", "origin", "main")
		tmp := t.TempDir()
		s := Site{Repo: "https://example.org/a.git"}
		_, err := fetchTree(t.Context(), tmp, s)
		if kind == "Dockerfile" || kind == "compose.yaml" {
			must(t, err)
			src, err := scanTree(t.Context(), filepath.Join(tmp, "tree"), nil, true)
			must(t, err)
			_, err = detect(t.Context(), nil, &s, src)
			must(t, err)
			if s.Inner != 3000 || !slices.Contains([]string{s.Compose, s.Docker}, kind) {
				t.Fatal("did not detect", kind)
			}
		} else if err == nil || !strings.Contains(err.Error(), kind) {
			t.Fatal("missing error for", kind, err)
		}
	}
}

func TestRepoAddress(t *testing.T) {
	for _, addr := range []string{"file:///tmp/repo", "https://example:omit@example.org/a", "https://omit@example.org/a", "ssh://git:omit@example.org/a", "https://example.org/a?token=omit", "git@host:repo?omit"} {
		if _, err := repoAddress(addr); err != badRepo {
			t.Fatal("unsafe address error")
		}
	}
	for _, addr := range []string{"studio/shop", "https://example.org/studio/shop.git", "ssh://git@example.org:2222/studio/shop.git", "git@example.org:studio/shop.git"} {
		_, err := repoAddress(addr)
		must(t, err)
	}
}

// A repository can be read before anyone trusts it, and a trusted one also serves what strangers propose.
func TestStrangeCode(t *testing.T) {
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

func TestRemovedSiteLeavesTasks(t *testing.T) {
	f := settings.Files{Data: map[string]string{"tasks/draft.yaml": "kind: text\na_day: 7\nsites: [shop, blog]\n", "tasks/draft.md": "Draft.", "tasks/other.yaml": "sites: [blog]\n"}}
	changes := removed(f, "shop")
	if len(changes) != 2 || changes["sites/shop.yaml"] != "" {
		t.Fatal(changes)
	}
	for path, data := range changes {
		f.Data[path] = data
	}
	if d, err := f.Task("draft"); err != nil || len(d.Sites) != 1 || d.Sites[0] != "blog" || d.ADay != 7 || d.Prompt != "Draft." {
		t.Fatal(d, err)
	}
}
