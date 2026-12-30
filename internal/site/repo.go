package site

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/cron"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
)

var (
	githubName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]*/[a-zA-Z0-9_.-]+$`)
	scpAddress = regexp.MustCompile(`^git@[a-zA-Z0-9][a-zA-Z0-9.-]*:[a-zA-Z0-9_./-]+$`)
	badRepo    = errors.New("use OWNER/REPO or an HTTPS or SSH Git address without credentials")
)

func githubRepo(name string) bool {
	return githubName.MatchString(name) && filepath.Clean(name) == name
}

func repoAddress(repo string) (string, error) {
	if notify.CheckSecret("repository", repo) != nil {
		return "", badRepo
	}
	if githubRepo(repo) {
		return "https://github.com/" + strings.TrimSuffix(repo, ".git") + ".git", nil
	}
	if scpAddress.MatchString(repo) {
		return repo, nil
	}
	u, err := url.Parse(repo)
	if err != nil || u.Hostname() == "" || strings.HasPrefix(u.Hostname(), "-") || len(u.Path) < 2 || strings.ContainsAny(repo, "?#%\\ \t\r\n") {
		return "", badRepo
	}
	if u.Scheme == "https" && u.User == nil || u.Scheme == "ssh" && (u.User == nil || u.User.String() == "git") {
		return repo, nil
	}
	return "", badRepo
}

// Two bare names always mean GitHub, even if that folder exists here.
func publishSource(c *cli.Ctx, s *Site) error {
	oldRepo, oldDir := s.Repo, s.Dir
	if c.Has("source") {
		name, ref, hasRef := strings.Cut(c.Text("source"), "#")
		repo := ""
		if githubRepo(name) || strings.Contains(name, "://") || strings.HasPrefix(name, "git@") || strings.Contains(name, "?") {
			if hasRef && ref == "" {
				return errors.New("give a branch or tag after #")
			}
			repo = name
		} else {
			ref = ""
		}
		s.Repo, s.Ref, s.Dir = repo, ref, ""
		s.SourceMachine, s.SourceFolder, s.Project = "", "", ""
	}
	if c.Has("source") || c.Has("--include") {
		s.Include = c.All("--include")
	}
	if len(c.Rest) > 0 {
		if !c.Has("source") {
			return errors.New("give the port the command listens on, such as lynk site publish NAME 3000 -- COMMAND")
		}
		if _, err := strconv.Atoi(c.Text("source")); err != nil {
			return errors.New("use -- COMMAND with a port number, not a folder or repository")
		}
		if err := notify.CheckSecret("command", cron.Line(c.Rest)); err != nil {
			return err
		}
	}
	if c.Has("--dir") {
		if len(c.Rest) == 0 && (s.Repo == "" || !filepath.IsLocal(c.Text("--dir"))) {
			return errors.New("use --dir with a folder inside the repository, or with -- COMMAND")
		}
		if s.Repo != "" {
			s.Dir = filepath.Clean(c.Text("--dir"))
		}
	}
	if s.Repo != oldRepo || s.Repo != "" && s.Dir != oldDir {
		s.Compose, s.Docker, s.Service, s.Inner, s.To = "", "", "", 0, ""
	}
	if s.Repo != "" {
		return validateRepo(*s)
	}
	if c.Has("--trust") {
		return badRepo
	}
	return nil
}

func projectRepo(f settings.Files, repo string) bool {
	id := func(name string) string {
		addr, _ := repoAddress(name)
		for _, prefix := range []string{"https://github.com/", "git@github.com:", "ssh://git@github.com/"} {
			if path, ok := strings.CutPrefix(addr, prefix); ok && githubRepo(path) {
				return strings.ToLower(strings.TrimSuffix(path, ".git"))
			}
		}
		return addr
	}
	want := id(repo)
	for _, name := range f.Names("projects") {
		if p, err := project.Get(f, name); err == nil && want == id(p.Repo) {
			return true
		}
	}
	return false
}

// again is the command as it was given, with something added. The source and every other choice stay.
func again(c *cli.Ctx, verb, more string) string {
	args := []string{"lynk", "site", verb}
	simple := regexp.MustCompile(`^[a-zA-Z0-9_./:@#-]+$`)
	for _, a := range cli.Commands(Commands()).Find("site", verb).Args {
		for _, value := range c.All(a.Name) {
			if strings.HasPrefix(a.Name, "--") {
				args = append(args, a.Name)
			}
			if a.Is != cli.Switch {
				if !simple.MatchString(value) || strings.HasPrefix(value, "#") {
					value = "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
				}
				args = append(args, value)
			}
		}
	}
	if c.JSON {
		args = append(args, "--json")
	}
	if more != "" {
		args = append(args, more)
	}
	if len(c.Rest) > 0 {
		args = append(args, "--")
		for _, value := range c.Rest {
			if !simple.MatchString(value) || strings.HasPrefix(value, "#") {
				value = "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
			}
			args = append(args, value)
		}
	}
	return strings.Join(args, " ")
}

func publishRemote(c *cli.Ctx, f settings.Files, s Site, q request, pw string) error {
	if c.Has("--on") && s.On != "" && c.Text("--on") != s.On {
		return cli.Fix("site_location", "move the site to change machines", "lynk site move "+s.Name+" "+c.Text("--on"), true)
	}
	on := s.SourceMachine
	q.Action, q.Dry, q.Version.Note = "republish", c.Has("--dry-run"), c.Text("--note")
	ask := false
	if s.Repo != "" {
		if s.On == "" {
			choice, err := place(c, c.Node, machine.Need{Only: c.Text("--on"), Group: "sites"})
			if err != nil {
				return err
			}
			s.On = choice.Machine
		}
		old, _ := Get(f, s.Name)
		ask = !c.Has("--trust") && (s.Repo != old.Repo && !projectRepo(f, s.Repo) || strangeRef(s.Ref, old.Ref))
		on, q.Action, q.Dry = s.On, "repository", q.Dry || ask
	} else if on == "" || s.SourceFolder == "" {
		return cli.Fix("site_source", "publish from the source machine first, or give a repository", "lynk site publish "+s.Name+" FOLDER", true)
	}
	q.Spec = settings.Encode(s)
	ans, err := follow(c, on, q, nil)
	if err != nil {
		var problem *cli.Problem
		if s.Repo != "" || errors.As(err, &problem) {
			return err
		}
		return cli.Fix("site_source", "could not publish from "+on+". Check that machine and folder before publishing again. "+err.Error(), "lynk site publish "+s.Name+" FOLDER", true)
	}
	if ans.Plan != nil {
		if !q.Dry {
			for _, w := range ans.Warnings {
				if !slices.Contains(ans.Plan.Warnings, w) {
					ans.Plan.Warnings = append(ans.Plan.Warnings, w)
				}
			}
			ans.Plan.finish(ans)
		}
		showPlan(c, *ans.Plan)
	}
	if ask {
		const why = "Building this app can run code from the repository. Only continue if you trust it."
		p := &cli.Problem{Code: "repo_not_trusted", Text: why, Next: []cli.Next{{Command: again(c, "publish", "--trust"), Why: why, Ask: true}}}
		c.Say("%s", why)
		if !c.Has("--dry-run") {
			c.Attention()
			c.Say("%s", p.Next[0].Command)
			c.Set("error", p.Text)
		}
		for key, value := range p.Details() {
			c.Set(key, value)
		}
	}
	if ans.Text != "" {
		c.Say("%s", ans.Text)
	}
	if ans.Site.On != "" {
		c.Set("site", ans.Site)
		c.Set("state", ans.State)
		c.Set("address", Address(f, ans.Site))
		c.Say("%s  %s", Address(f, ans.Site), ans.State.State)
	}
	if pw != "" && !q.Dry {
		c.Say("User site  Password %s", pw)
	}
	return nil
}

var commitID = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)

// A pull request or a commit of a fork is reachable through a trusted repository, but anyone can have written it.
func strangeRef(ref, old string) bool {
	name := strings.TrimPrefix(ref, "refs/") // Git finds refs/pull/7/head as pull/7/head too
	if name != ref && !strings.HasPrefix(name, "heads/") && !strings.HasPrefix(name, "tags/") || strings.HasPrefix(name, "pull/") || strings.HasPrefix(name, "merge-requests/") {
		return true
	}
	return ref != old && commitID.MatchString(ref)
}

func repoGit(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "credential.interactive=false"}, args...)...)
	cmd.Dir = dir
	env := slices.DeleteFunc(os.Environ(), func(s string) bool { return strings.HasPrefix(s, "GIT_") })
	cmd.Env = append(env, "GIT_ALLOW_PROTOCOL=https:ssh", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/bin/false", "GIT_SSH_COMMAND=ssh -o BatchMode=yes", "GCM_INTERACTIVE=never")
	return cmd
}

var fetchRef = (*exec.Cmd).Run

func fetchTree(ctx context.Context, tmp string, s Site) (Version, error) {
	var v Version
	addr, err := repoAddress(s.Repo)
	if err != nil {
		return v, err
	}
	ref := s.Ref
	if ref == "" {
		ref = "HEAD"
	}
	if _, err := exec.LookPath("git"); err != nil {
		return v, errors.New("install Git on " + s.On + " and try again")
	}
	if strings.HasPrefix(ref, "-") || repoGit(ctx, tmp, "check-ref-format", "--allow-onelevel", ref).Run() != nil {
		return v, errors.New("choose a Git branch, tag or commit after #")
	}
	// Keep Git metadata outside the tree. Never check out files: a checkout
	// would let repository attributes select filters installed on this host.
	dir := filepath.Join(tmp, "tree")
	if repoGit(ctx, tmp, "init", "--quiet", "--template=", "--separate-git-dir="+filepath.Join(tmp, "git"), dir).Run() != nil {
		return v, errors.New("cannot prepare the repository. Check Git and free space on " + s.On)
	}
	if fetchRef(repoGit(ctx, dir, "fetch", "--quiet", "--depth=1", "--no-tags", "--no-recurse-submodules", "--", addr, ref)) != nil {
		return v, fmt.Errorf("cannot fetch the repository on %s. Check the address and ref. Run gh auth login and gh auth setup-git there for GitHub, or set up an SSH deploy key", s.On)
	}
	b, err := repoGit(ctx, dir, "log", "-1", "--no-show-signature", "--format=%H %s", "FETCH_HEAD").Output()
	if err != nil {
		return v, errors.New("cannot read the commit. Check the branch or tag")
	}
	v.Commit, v.Note, _ = strings.Cut(strings.TrimSuffix(string(b), "\n"), " ")
	v.Ref = ref
	subject := strings.Join(strings.FieldsFunc(v.Note, unicode.IsControl), " ")
	v.Note = fmt.Sprintf("%s %.10s %.512s", ref, v.Commit, notify.Redact(subject))
	return v, exportTree(ctx, dir)
}

func exportTree(ctx context.Context, dir string) (err error) {
	tree, err := repoGit(ctx, dir, "ls-tree", "-rz", "FETCH_HEAD").Output()
	if err != nil {
		return errors.New("cannot list the repository files")
	}
	var ids strings.Builder
	type blob struct {
		path string
		mode os.FileMode
	}
	var files []blob
	for entry := range bytes.SplitSeq(tree, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		info, path, _ := strings.Cut(string(entry), "\t")
		mode, id, _ := strings.Cut(info, " blob ")
		file := blob{path: path, mode: 0644}
		switch mode {
		case "100644":
		case "100755":
			file.mode = 0755
		case "120000":
			return errors.New("replace symbolic links with ordinary files before publishing")
		default:
			return errors.New("publish without Git submodules. Copy their files into the repository first")
		}
		if !filepath.IsLocal(path) || filepath.Clean(path) != path || slices.Contains(strings.Split(strings.ToLower(path), "/"), ".git") {
			return errors.New("invalid path in repository")
		}
		ids.WriteString(id + "\n")
		files = append(files, file)
	}
	cmd := repoGit(ctx, dir, "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(ids.String())
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	defer func() {
		if e := cmd.Wait(); err == nil && e != nil {
			err = errors.New("cannot read Git objects")
		}
	}()
	defer out.Close()
	r := bufio.NewReader(out)
	for _, file := range files {
		header, err := r.ReadString('\n')
		_, size, ok := strings.Cut(strings.TrimSpace(header), " blob ")
		n, e := strconv.ParseInt(size, 10, 64)
		if err != nil || !ok || e != nil || n < 0 {
			return errors.New("cannot read a Git object")
		}
		const pointer = "version https://git-lfs.github.com/spec/"
		b, _ := r.Peek(int(min(n, int64(len(pointer)))))
		if string(b) == pointer {
			return errors.New("Git LFS files need their contents. Publish from a folder with Git LFS installed")
		}
		path := filepath.Join(dir, file.path)
		if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, file.mode)
		if err != nil {
			return err
		}
		_, err = io.CopyN(f, r, n)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
		if sep, err := r.ReadByte(); err != nil || sep != '\n' {
			return errors.New("incomplete Git object")
		}
	}
	return nil
}

func validateRepo(s Site) error {
	if _, err := repoAddress(s.Repo); err != nil {
		return err
	}
	if s.SourceFolder != "" || s.SourceMachine != "" || s.Dir != "" && !filepath.IsLocal(s.Dir) {
		return errors.New("use a folder inside the repository")
	}
	if notify.CheckSecret("ref", s.Ref) != nil || strings.ContainsAny(s.Ref, "?#:") {
		return badRepo
	}
	return nil
}

func (j *job) sameCommit(old, s Site, v Version) bool {
	s.By = old.By
	if j.live.Version != old.Version || old.Version == 0 || settings.Encode(s) != settings.Encode(old) {
		return false
	}
	// A container that was started before the site had a key still needs it.
	if s.Salt != "" && containerized(s) && !strings.Contains(string(fileBytes(j.live.File)), appFile(j.Node, j.name)) {
		return false
	}
	// New keys reach a container only when it starts again.
	env, _ := os.Stat(j.path("env"))
	started, _ := os.Stat(j.path("live.json"))
	if env != nil && started != nil && env.ModTime().After(started.ModTime()) {
		return false
	}
	var live release
	return read(filepath.Join(j.version(old.Version), "version.json"), &live) == nil &&
		live.Repo == v.Repo && live.Ref == v.Ref && live.Dir == v.Dir && live.Commit == v.Commit
}
