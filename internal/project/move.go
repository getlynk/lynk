package project

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
)

var errMove = errors.New("cannot move the checkout safely. The source is still running")

func snapshotTree(ctx context.Context, root string, s instance, dst io.Writer) error {
	s.Dir, _ = filepath.Rel(root, s.Dir)
	for i, a := range s.Args {
		if within(root, a) {
			s.Args[i] = "$CHECKOUT" + strings.TrimPrefix(a, root)
		}
	}
	if filepath.IsAbs(s.Args[0]) {
		s.Args[0] = filepath.Base(s.Args[0])
	}
	b, e := json.Marshal(s)
	if e != nil {
		return e
	}
	w := tar.NewWriter(dst)
	if e = w.WriteHeader(&tar.Header{Name: "server.json", Size: int64(len(b)), Mode: 0600}); e != nil {
		return e
	}
	if _, e = w.Write(b); e != nil {
		return e
	}
	paths, e := git(ctx, root, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--deduplicate")
	if e != nil {
		return e
	}
	for p := range strings.SplitSeq(paths, "\x00") {
		if p == "" {
			continue
		}
		if !relative(p) {
			return errMove
		}
		if envName(p) || secretFile.MatchString(p) {
			continue
		}
		path := filepath.Join(root, p)
		st, e := os.Lstat(path)
		if os.IsNotExist(e) {
			continue
		}
		if e == nil && st.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil || !safeLink(p, target) {
				return errMove
			}
			if err = w.WriteHeader(&tar.Header{Name: "tree/" + p, Linkname: target, Typeflag: tar.TypeSymlink, Mode: 0777}); err != nil {
				return err
			}
			continue
		}
		if e != nil || !st.Mode().IsRegular() {
			return errMove
		}
		if e = w.WriteHeader(&tar.Header{Name: "tree/" + p, Size: st.Size(), Mode: int64(st.Mode().Perm())}); e != nil {
			return e
		}
		f, e := os.Open(path)
		if e != nil {
			return e
		}
		_, e = io.Copy(w, f)
		f.Close()
		if e != nil {
			return e
		}
	}
	return w.Close()
}

func move(c *cli.Ctx, s instance) error {
	m := c.Text("machine")
	if _, e := c.Node.Find(m); e != nil {
		return e
	}
	if m == c.Node.Name || len(s.Args) == 0 {
		return errMove
	}
	root, e := rootOf(c, s.Dir)
	if e != nil {
		return errMove
	}
	r, w := io.Pipe()
	defer r.Close()
	s.Args = append([]string{}, s.Args...)
	go func() { w.CloseWithError(snapshotTree(c, root, s, w)) }()
	res, e := c.Node.Peer(c, m, "POST", "/server/move", nil, r)
	if e != nil {
		return errMove
	}
	res.Body.Close()
	c.Say("%s is listening on %s at %v", s.Name, m, s.Ports)
	return nil
}

func safeLink(name, target string) bool {
	if target == "" || filepath.IsAbs(target) {
		return false
	}
	dest := filepath.Join(filepath.Dir(name), target)
	return relative(dest) && !envName(dest) && !secretFile.MatchString(dest)
}
func unpackTree(t *tar.Reader, root string) error {
	links := map[string]string{}
	for {
		h, e := t.Next()
		if e == io.EOF {
			// Directory creation and all file writes finish before any link exists.
			dir, err := os.OpenRoot(root)
			if err != nil {
				return errMove
			}
			defer dir.Close()
			for name, target := range links {
				if dir.Symlink(target, name) != nil {
					return errMove
				}
			}
			for name := range links {
				if _, err = dir.Stat(name); err != nil && !os.IsNotExist(err) {
					return errMove
				}
			}
			return nil
		}
		if e != nil {
			return errMove
		}
		p, ok := strings.CutPrefix(h.Name, "tree/")
		if !ok || !relative(p) || envName(p) || secretFile.MatchString(p) || h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeSymlink {
			return errMove
		}
		path := filepath.Join(root, p)
		if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			return errMove
		}
		if h.Typeflag == tar.TypeSymlink {
			if !safeLink(p, h.Linkname) {
				return errMove
			}
			links[p] = h.Linkname
			continue
		}
		f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, os.FileMode(h.Mode)&0700)
		if e != nil {
			return errMove
		}
		_, e = io.Copy(f, t)
		if errors.Join(e, f.Close()) != nil {
			return errMove
		}
	}
}

func receive(ctx context.Context, n *node.Node, src io.Reader) error {
	t := tar.NewReader(src)
	h, e := t.Next()
	var s instance
	if e != nil || h.Name != "server.json" || h.Size > 1<<20 || json.NewDecoder(t).Decode(&s) != nil || s.Kind != "dev" || !filepath.IsLocal(s.Dir) || len(s.Args) == 0 || len(s.Ports) == 0 || protected(n, s) {
		return errMove
	}
	p, e := Get(n.Settings(), s.Project)
	if e != nil {
		return errMove
	}
	parent := filepath.Join(n.Home, "code", "moved")
	if os.MkdirAll(parent, 0700) != nil {
		return errMove
	}
	root, e := os.MkdirTemp(parent, p.Name+"-")
	if e != nil {
		return errMove
	}
	started := false
	defer func() {
		if !started {
			os.RemoveAll(root)
		}
	}()
	if unpackTree(t, root) != nil {
		return errMove
	}
	if _, e = git(ctx, root, "init", "-q"); e != nil {
		return errMove
	}
	if _, e = git(ctx, root, "remote", "add", "origin", remote(p.Repo)); e != nil {
		return errMove
	}
	cmd := exec.CommandContext(ctx, node.Program(), "project", "ready")
	cmd.Dir = root
	cmd.Env = n.Env()
	if e = cmd.Run(); e != nil && (cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 3) {
		return errors.New("project ready failed on the destination")
	}
	s.Dir = filepath.Join(root, s.Dir)
	for i, a := range s.Args {
		s.Args[i] = strings.ReplaceAll(a, "$CHECKOUT", root)
	}
	e = launch(ctx, n, s)
	started = e == nil
	return e
}
