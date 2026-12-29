package project

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/t3"
)

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func lock(ctx context.Context, n *node.Node, key string) (func(), error) {
	dir := n.State("locks")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, digest([]byte(key))), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if err != syscall.EWOULDBLOCK {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(40 * time.Millisecond):
		}
	}
}

func gitEnv() []string {
	return append(slices.DeleteFunc(os.Environ(), func(s string) bool { return strings.HasPrefix(s, "GIT_") }), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
}
func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "user.name=LYNK", "-c", "user.email=lynk@localhost", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	b, err := cmd.Output()
	if err != nil {
		why := fmt.Errorf("git %s failed in %s", args[0], dir)
		if args[0] == "check-ignore" || args[0] == "rev-parse" || args[0] == "remote" || args[0] == "rev-list" {
			return "", why
		}
		return "", diagnostics(ctx, Project{}, dir).failure(why, err)
	}
	return strings.TrimSuffix(string(b), "\n"), nil
}

var slug = regexp.MustCompile(`^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$`)

func remote(repo string) string {
	if slug.MatchString(repo) {
		return "https://github.com/" + strings.TrimSuffix(repo, ".git") + ".git"
	}
	return repo
}

func canonical(repo string) string {
	return strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(remote(repo), "git@github.com:"), "https://github.com/"), ".git")
}

func validRepo(repo string) bool {
	if strings.ContainsAny(repo, "\n\r\t?#") || strings.HasPrefix(repo, "-") {
		return false
	}
	if filepath.IsAbs(repo) || slug.MatchString(repo) || strings.HasPrefix(repo, "git@") && strings.Contains(repo, ":") {
		return true
	}
	u, err := url.Parse(repo)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "https" && u.User == nil || u.Scheme == "ssh" && (u.User == nil || u.User.String() == "git")
}

func init() {
	settings.Check("projects", func(f settings.Files, name string) error {
		p, e := Get(f, name)
		if e != nil {
			return e
		}
		if !validRepo(p.Repo) {
			return errors.New("use OWNER/REPO or a Git address without credentials")
		}
		if p.Dir != "" && !relative(p.Dir) {
			return errors.New("dir must be under the home folder")
		}
		for _, rel := range p.Env {
			if !relative(rel) || !envName(rel) {
				return errors.New("use a relative env file path")
			}
		}
		for _, app := range p.Apps {
			if app.ID == "" || app.Dir != "" && app.Dir != "." && !relative(app.Dir) {
				return errors.New("check the app id and folder")
			}
		}
		for port := range p.Ports {
			if port < 1 || port > 65535 {
				return errors.New("use ports from 1 to 65535")
			}
		}
		for _, s := range p.Services {
			if s.Name == "" || (s.Env == "") == (s.Port == 0) || s.Port < 0 || s.Port > 65535 || s.Env != "" && !validKey.MatchString(s.Env) || s.Check != "" && s.Check != "postgres" && !strings.HasPrefix(s.Check, "/") {
				return errors.New("each service needs a name, a port or env key, and optionally postgres or an HTTP path to check")
			}
		}
		if d := p.Database; d != nil {
			return checkDB(d)
		}
		return nil
	})
}

func relative(p string) bool {
	return filepath.IsLocal(p) && filepath.Clean(p) == p && p != "." && !slices.Contains(strings.Split(p, "/"), ".git") && !strings.ContainsAny(p, "\r\n\x00")
}

func (p Project) dir(n *node.Node) string {
	if p.Dir == "" {
		return filepath.Join(n.Home, "code", p.Name)
	}
	return filepath.Join(n.Home, p.Dir)
}

func Folder(n *node.Node, name string) (string, error) {
	p, e := Get(n.Settings(), name)
	if e != nil {
		return "", e
	}
	dir := p.dir(n)
	if _, e = os.Stat(filepath.Join(dir, ".git")); e != nil {
		return "", node.Fix("project_missing", name+" is missing here", "lynk project sync", false)
	}
	return dir, nil
}

func rootOf(ctx context.Context, dir string) (string, error) {
	if dir == "" {
		return "", errors.New("missing checkout folder")
	}
	return git(ctx, dir, "rev-parse", "--show-toplevel")
}

func Of(ctx context.Context, n *node.Node, dir string) (Project, bool) {
	if dir == "" {
		return Project{}, false
	}
	f := n.Settings()
	root, e := rootOf(ctx, dir)
	if e != nil {
		return Project{}, false
	}
	common, _ := git(ctx, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	repo, _ := git(ctx, root, "remote", "get-url", "origin")
	for _, name := range f.Names("projects") {
		p, e := Get(f, name)
		if e != nil {
			continue
		}
		if repo != "" && canonical(repo) == canonical(p.Repo) || (repo == "" || p.Live) && (root == p.dir(n) || filepath.Dir(common) == p.dir(n)) {
			return p, true
		}
	}
	return Project{}, false
}

func here(ctx context.Context, n *node.Node, dir string) (Project, string, error) {
	p, ok := Of(ctx, n, dir)
	if !ok {
		return p, "", node.Fix("project_unknown", "this folder is not in a known project", "lynk project add REPO", false)
	}
	root, e := rootOf(ctx, dir)
	return p, root, e
}

func trees(ctx context.Context, dir string) []string {
	s, _ := git(ctx, dir, "worktree", "list", "--porcelain", "-z")
	var out []string
	for item := range strings.SplitSeq(s, "\x00") {
		if path, ok := strings.CutPrefix(item, "worktree "); ok {
			out = append(out, path)
		}
	}
	return out
}

func checkout(ctx context.Context, n *node.Node, p Project) Checkout {
	dir := p.dir(n)
	s := Checkout{Dir: dir}
	repo, e := git(ctx, dir, "remote", "get-url", "origin")
	if e != nil || canonical(repo) != canonical(p.Repo) {
		s.Problem = "missing or different repository"
		return s
	}
	s.Branch, _ = git(ctx, dir, "branch", "--show-current")
	changed, e := git(ctx, dir, "status", "--porcelain", "-z", "--untracked-files=normal")
	if e != nil {
		s.Problem = "cannot check for edits"
		return s
	}
	s.Changed = strings.Count(changed, "\x00")
	ahead, e := git(ctx, dir, "rev-list", "--count", "HEAD", "--branches", "--not", "--remotes")
	if e != nil {
		s.Problem = "cannot check for unpushed commits"
		return s
	}
	s.Ahead, _ = strconv.Atoi(ahead)
	behind, _ := git(ctx, dir, "rev-list", "--count", "HEAD..@{upstream}")
	s.Behind, _ = strconv.Atoi(behind)
	s.Worktrees = max(0, len(trees(ctx, dir))-1)
	if st, e := os.Stat(filepath.Join(dir, ".git", "FETCH_HEAD")); e == nil {
		s.Fetched = st.ModTime()
	}
	return s
}

func eachProject(n *node.Node, fn func(Project)) {
	f := n.Settings()
	for _, name := range f.Names("projects") {
		if p, e := Get(f, name); e == nil && p.enabled(n.Name) {
			fn(p)
		}
	}
}

var saveProject = t3.EnsureProject

const setupCommand = `"$HOME/.local/bin/lynk" project ready || [ $? -eq 3 ]`

func (p Project) liveMain(ctx context.Context, n *node.Node, root string) bool {
	return p.Live && p.mainCheckout(ctx, n, root)
}

var errLive = errors.New("this is a live checkout. Use a worktree")

func (p Project) enabled(name string) bool {
	return !slices.Contains(p.Off, name) && (len(p.Only) == 0 || slices.Contains(p.Only, name))
}
func (p Project) mainCheckout(ctx context.Context, n *node.Node, root string) bool {
	if root == p.dir(n) {
		return true
	}
	dirs, e := git(ctx, root, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	own, shared, ok := strings.Cut(dirs, "\n")
	return e != nil || !ok || own == shared
}

func syncOne(ctx context.Context, n *node.Node, p Project, dry bool) (string, error) {
	dir := p.dir(n)
	if !validRepo(p.Repo) || !relative(strings.TrimPrefix(dir, n.Home+"/")) {
		return "", errors.New("check the project path and Git address")
	}
	done, e := lock(ctx, n, "sync:"+dir)
	if e != nil {
		return "", e
	}
	defer done()
	what := "register"
	pull := !p.Live && (p.Pull == nil || *p.Pull)
	if _, e = os.Lstat(dir); os.IsNotExist(e) {
		what = "clone and register"
		if dry {
			return what, nil
		}
		if e = os.MkdirAll(filepath.Dir(dir), 0700); e != nil {
			return "", e
		}
		tmp, err := os.MkdirTemp(filepath.Dir(dir), ".lynk-clone-*")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(tmp)
		if _, e = git(ctx, filepath.Dir(dir), "clone", "--", remote(p.Repo), tmp); e != nil {
			return "", e
		}
		if e = os.Rename(tmp, dir); e != nil {
			return "", e
		}
	} else {
		s := checkout(ctx, n, p)
		if s.Problem != "" {
			return "", errors.New(s.Problem)
		}
		if !pull {
			what = "register without pulling"
		} else if s.Ahead+s.Changed != 0 {
			what = "leave local work in place and register"
		} else if s.Branch != "" {
			what = "fetch and fast-forward if behind"
			if !dry {
				if _, e = git(ctx, dir, "fetch", "origin"); e != nil {
					return "", e
				}
				s = checkout(ctx, n, p)
				if s.Problem == "" && s.Behind > 0 && s.Changed+s.Ahead == 0 {
					if _, e = git(ctx, dir, "merge", "--ff-only", "--no-overwrite-ignore", "@{upstream}"); e != nil {
						return "", e
					}
				}
			}
		}
	}
	if dry {
		return what, nil
	}
	return what, saveProject(ctx, n, t3.Project{Title: p.Name, Dir: dir, Setup: setupCommand, AutoPull: pull})
}

func syncLocal(ctx context.Context, n *node.Node, dry bool) map[string]string {
	out := map[string]string{}
	eachProject(n, func(p Project) {
		msg, e := syncOne(ctx, n, p, dry)
		if e != nil {
			msg = "failed: " + e.Error()
		}
		out[p.Name] = msg
	})
	return out
}
