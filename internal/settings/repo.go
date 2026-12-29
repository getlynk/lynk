package settings

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Repo is the original, on the hub: a Git repository without a working folder. Everything is read from a commit and a change
// becomes one in a single step, so nobody ever sees half of it, whatever stops us in between.
type Repo struct{ Dir string }

func (r *Repo) git(ctx context.Context, in string, env []string, args ...string) (string, error) {
	c := exec.CommandContext(ctx, "git", append([]string{"-C", r.Dir, "-c", "core.fsync=all"}, args...)...)
	// Neither the person's own Git settings nor a Git that called us may have a say here.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			c.Env = append(c.Env, kv)
		}
	}
	c.Env = append(c.Env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=lynk", "GIT_AUTHOR_EMAIL=lynk@localhost", "GIT_COMMITTER_NAME=lynk", "GIT_COMMITTER_EMAIL=lynk@localhost")
	c.Env = append(c.Env, env...)
	c.Stdin = strings.NewReader(in)
	var out, errs strings.Builder
	c.Stdout, c.Stderr = &out, &errs
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errs.String()))
	}
	return out.String(), nil
}

// line is git with an answer of one line.
func (r *Repo) line(ctx context.Context, in string, env []string, args ...string) (string, error) {
	s, err := r.git(ctx, in, env, args...)
	return strings.TrimSpace(s), err
}

// Create starts a new network.
func Create(ctx context.Context, dir string, n Network, first Machine) (*Repo, error) {
	r := &Repo{Dir: dir}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if _, err := r.git(ctx, "", nil, "rev-parse", "--verify", "-q", "HEAD"); err == nil {
		return nil, fmt.Errorf("there is a network in %s already", dir)
	}
	if _, err := r.git(ctx, "", nil, "init", "-q", "--bare", "-b", "main"); err != nil {
		return nil, err
	}
	files := map[string]string{"network.yaml": Encode(n), "machines/" + first.Name + ".yaml": Encode(first)}
	f := Files{Data: files}
	if err := f.Valid(slices.Sorted(maps.Keys(files))); err != nil {
		return nil, err
	}
	_, err := r.commit(ctx, "", first.Name, "A new network", files)
	return r, err
}

// Load reads everything as it is now.
func (r *Repo) Load(ctx context.Context) (Files, error) {
	f := Files{Data: map[string]string{}}
	var err error
	if f.Rev, err = r.line(ctx, "", nil, "rev-parse", "--verify", "HEAD"); err != nil {
		return f, err
	}
	all, err := r.git(ctx, "", nil, "archive", "--format=tar", f.Rev)
	if err != nil {
		return f, err
	}
	for t := tar.NewReader(strings.NewReader(all)); ; {
		h, err := t.Next()
		if err == io.EOF {
			return f, nil
		} else if err != nil {
			return f, err
		}
		if h.Typeflag == tar.TypeReg {
			b, err := io.ReadAll(t)
			if err != nil {
				return f, err
			}
			f.Data[h.Name] = string(b)
		}
	}
}

// Save applies a change on top of what is there now. A change from an older revision is fine as long as nobody touched the same files.
func (r *Repo) Save(ctx context.Context, c Change) (Files, error) {
	for {
		next, err := r.save(ctx, c)
		if !errors.Is(err, errMoved) {
			return next, err
		}
	}
}

var errMoved = errors.New("someone else saved at the same moment")

func (r *Repo) save(ctx context.Context, c Change) (Files, error) {
	now, err := r.Load(ctx)
	if err != nil {
		return now, err
	}
	paths := slices.Sorted(maps.Keys(c.Files))
	if len(paths) == 0 {
		return now, nil
	}
	if c.Base != now.Rev {
		if _, err := r.git(ctx, "", nil, "cat-file", "-e", c.Base+"^{commit}"); err != nil {
			return now, fmt.Errorf("the change starts from a revision that this hub does not know. Load the settings again")
		}
		diff, err := r.line(ctx, "", nil, append([]string{"diff", c.Base, now.Rev, "--"}, paths...)...)
		if err != nil {
			return now, err
		}
		if diff != "" {
			return now, &Conflict{Paths: paths, Diff: diff}
		}
	}
	next := Files{Data: maps.Clone(now.Data)}
	for p, text := range c.Files {
		if text == "" {
			delete(next.Data, p)
		} else {
			next.Data[p] = text
		}
	}
	if err := next.Valid(paths); err != nil {
		return now, err
	}
	if maps.Equal(next.Data, now.Data) {
		return now, nil
	}
	why := strings.TrimSpace(c.Why)
	if why == "" {
		why = "Change " + strings.Join(paths, ", ")
	}
	if next.Rev, err = r.commit(ctx, now.Rev, c.By, why, c.Files); err != nil {
		return now, err
	}
	return next, nil
}

// commit puts files on top of the revision base, if that is still the newest one.
func (r *Repo) commit(ctx context.Context, base, by, why string, files map[string]string) (string, error) {
	tmp, err := os.MkdirTemp("", "lynk-index-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	by = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '<' || r == '>' || r < ' ' {
			return -1
		}
		return r
	}, by))
	if by == "" {
		by = "unknown"
	}
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(tmp, "index"), "GIT_AUTHOR_NAME=" + by}
	parent := []string{}
	if base != "" {
		if _, err := r.git(ctx, "", env, "read-tree", base); err != nil {
			return "", err
		}
		parent = []string{"-p", base}
	}
	var index strings.Builder
	for p, text := range files {
		if text == "" {
			fmt.Fprintf(&index, "0 %040d\t%s\x00", 0, p)
			continue
		}
		blob, err := r.line(ctx, text, env, "hash-object", "-w", "--stdin")
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&index, "100644 %s\t%s\x00", blob, p)
	}
	if _, err := r.git(ctx, index.String(), env, "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}
	tree, err := r.line(ctx, "", env, "write-tree")
	if err != nil {
		return "", err
	}
	next, err := r.line(ctx, why+"\n", env, append([]string{"commit-tree", tree}, parent...)...)
	if err != nil {
		return "", err
	}
	if base == "" {
		base = strings.Repeat("0", len(next)) // there must be none yet
	}
	for begin := time.Now(); ; {
		_, err := r.git(ctx, "", nil, "update-ref", "HEAD", next, base)
		if err == nil {
			break
		}
		if at, e := r.line(ctx, "", nil, "rev-parse", "--verify", "HEAD"); e == nil && at != base {
			return "", errMoved
		}
		// Git does not wait for HEAD while another save has it.
		if !strings.Contains(err.Error(), "HEAD.lock") || time.Since(begin) > 5*time.Second {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	_, _ = r.git(ctx, "", nil, "gc", "--auto", "-q")
	return next, nil
}

// Past is one change of a file.
type Past struct {
	Rev, By, Why, At string
}

// History of one path, newest first.
func (r *Repo) History(ctx context.Context, p string) ([]Past, error) {
	out, err := r.line(ctx, "", nil, "log", "-n", "100", "--format=%H%x1f%an%x1f%s%x1f%aI", "--", p)
	if err != nil || out == "" {
		return nil, err
	}
	var all []Past
	for line := range strings.SplitSeq(out, "\n") {
		x := strings.SplitN(line, "\x1f", 4)
		all = append(all, Past{x[0], x[1], x[2], x[3]})
	}
	return all, nil
}

// At gives a file as it was in a revision.
func (r *Repo) At(ctx context.Context, rev, p string) (string, error) {
	return r.git(ctx, "", nil, "show", rev+":"+p)
}
