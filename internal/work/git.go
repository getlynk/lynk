package work

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/project"
)

var fetching sync.Mutex

var commitID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// Use only committed objects and local transport. In particular, never run the project's hooks or filters.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitWith(ctx, alone(), dir, args...)
}

func alone() []string {
	return []string{"PATH=" + os.Getenv("PATH"), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=file"}
}

func gitWith(ctx context.Context, env []string, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = env
	b, err := cmd.Output()
	if err != nil {
		return "", errors.New("check the local repository and commit")
	}
	return strings.TrimSpace(string(b)), nil
}

// withoutFilters is alone, and turns off the programs that the configuration of a repository names for its files.
func withoutFilters(ctx context.Context, dir string) []string {
	names, _ := git(ctx, dir, "config", "--name-only", "--get-regexp", `^filter\..*\.(clean|smudge|process|required)$`) // none is an error too
	env, n := alone(), 0
	for name := range strings.SplitSeq(names, "\n") {
		if name == "" {
			continue
		}
		value := ""
		if strings.HasSuffix(name, ".required") {
			value = "false"
		}
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n, name), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n, value))
		n++
	}
	return append(env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", n))
}

func resolve(ctx context.Context, n *node.Node, name, ref string) (string, error) {
	dir, err := project.Folder(n, name)
	if err != nil {
		return "", err
	}
	if ref == "" {
		ref = "HEAD"
	}
	rev := func(ref string) (string, error) {
		return git(ctx, dir, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	}
	branch, remote := strings.CutPrefix(ref, "origin/")
	if !remote { // of a branch at origin the copy here may be old
		if sha, err := rev(ref); err == nil {
			return sha, nil
		}
	}
	if branch == "" || strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, ":*+ \n\r") {
		return "", errors.New("invalid base")
	}
	from, to := ref, "FETCH_HEAD"
	if remote {
		from, to = "+refs/heads/"+branch+":refs/remotes/"+ref, "refs/remotes/"+ref
	} else if commitID.MatchString(ref) {
		to = ref
	}
	fetching.Lock() // FETCH_HEAD is one file
	defer fetching.Unlock()
	// Only the original checkout may use its configured remote and credentials.
	cmd := exec.CommandContext(ctx, "git", "-c", "core.hooksPath=/dev/null", "fetch", "--no-tags", "--no-recurse-submodules", "origin", from)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME="+n.Home, "GIT_TERMINAL_PROMPT=0")
	if cmd.Run() != nil {
		return "", errors.New("could not find or fetch the base in the project checkout")
	}
	return rev(to)
}

func repository(ctx context.Context, n *node.Node, a attempt) (string, error) {
	if !commitID.MatchString(a.Base) || a.Since != "" && !commitID.MatchString(a.Since) {
		return "", errors.New("invalid work base")
	}
	if a.Root == "" {
		return project.Folder(n, a.Project)
	}
	repo := workDir(n, a.Root, "source")
	if _, err := os.Stat(filepath.Join(repo, ".git")); os.IsNotExist(err) && a.Root == a.Key {
		var src string
		if a.SourceRoot != "" {
			src = workDir(n, a.SourceRoot, "source")
		} else {
			src, err = project.Folder(n, a.Project)
			if err != nil {
				return "", err
			}
		}
		// Publish a complete repository in one rename, so an interrupted setup can be retried.
		tmp, err := os.MkdirTemp(filepath.Dir(repo), ".source-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(tmp)
		if _, err = git(ctx, tmp, "init", "-q", "--initial-branch=work"); err != nil {
			return "", err
		}
		end := "--depth=1"
		if a.Since != "" { // a review has to see what changed: everything after this commit, and nothing before it
			if _, err = git(ctx, tmp, "fetch", "--no-tags", end, "--no-write-fetch-head", src, a.Since+":refs/heads/before"); err != nil {
				return "", err
			}
			end = "--update-shallow" // the source can be such a repository too
		}
		if _, err = git(ctx, tmp, "fetch", "--no-tags", end, "--no-write-fetch-head", src, a.Base+":refs/heads/base"); err != nil {
			return "", err
		}
		if _, err = git(ctx, tmp, "update-ref", "refs/heads/work", a.Base); err != nil {
			return "", err
		}
		if err = os.Rename(tmp, repo); err != nil {
			return "", err
		}
	}
	if remotes, err := git(ctx, repo, "remote"); err != nil || remotes != "" {
		return "", errors.New("work needs its local repository without remotes")
	}
	if _, err := git(ctx, repo, "cat-file", "-e", a.Base+"^{commit}"); err != nil {
		return "", err
	}
	// The exact commit cannot be checked out without a tracked environment file, in whatever folder. Its history here has it too.
	files, err := git(ctx, repo, "ls-tree", "-r", "--name-only", a.Base)
	if err != nil {
		return "", err
	}
	objects, err := git(ctx, repo, "rev-list", "--objects", a.Base) // names equal files only once
	if err != nil {
		return "", err
	}
	for path := range strings.SplitSeq(files+"\n"+objects, "\n") {
		if id, rest, ok := strings.Cut(path, " "); ok && commitID.MatchString(id) {
			path = rest
		}
		if name := filepath.Base(path); name == ".env" || name == ".env.local" {
			return "", fmt.Errorf("cannot isolate a commit with %s in it", path)
		}
	}
	return repo, nil
}

// tree checks out the base for one attempt. An earlier agent could have changed the configuration of this repository.
func tree(ctx context.Context, n *node.Node, repo string, a attempt) (string, error) {
	dir := workDir(n, a.Key, "tree-"+a.ID)
	_, err := gitWith(ctx, withoutFilters(ctx, repo), repo, "-c", "submodule.recurse=false", "worktree", "add", "-q", "-b", "work-"+a.ID, dir, a.Base)
	return dir, err
}

// A missing T3 path must never make the project's own HEAD look like the result.
func resultCommit(ctx context.Context, n *node.Node, a attempt) string {
	if !filepath.IsAbs(a.Dir) || !commitID.MatchString(a.Base) {
		return ""
	}
	repo := workDir(n, a.Root, "source")
	if a.Root == "" {
		var err error
		repo, err = project.Folder(n, a.Project)
		if err != nil {
			return ""
		}
	}
	if node.Real(repo) == node.Real(a.Dir) {
		return ""
	}
	common, err := git(ctx, a.Dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || node.Real(common) != node.Real(filepath.Join(repo, ".git")) {
		return ""
	}
	head, err := git(ctx, a.Dir, "rev-parse", "--verify", "HEAD")
	if err != nil || head == a.Base {
		return ""
	}
	if _, err = git(ctx, a.Dir, "merge-base", "--is-ancestor", a.Base, head); err != nil {
		return ""
	}
	// In a worktree of the project the person's own filters belong to the files: without them a clean one looks changed.
	env := append(os.Environ(), "HOME="+n.Home, "GIT_TERMINAL_PROMPT=0")
	if a.Root != "" {
		env = withoutFilters(ctx, a.Dir)
	}
	if dirty, err := gitWith(ctx, env, a.Dir, "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=dirty"); err != nil || dirty != "" {
		return ""
	}
	return head
}

func workDir(n *node.Node, key, file string) string {
	// Keys can contain slashes and even "..".
	return n.Data("work", fmt.Sprintf("%x", sha256.Sum256([]byte(key))), file)
}
