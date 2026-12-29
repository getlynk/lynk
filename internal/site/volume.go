package site

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/docker"
	"golang.org/x/sys/unix"
)

// GNU tar and find see the same numeric users as the app, including with
// rootless Docker. Only one data directory is ever exposed to the helper.
var volumeImage = "debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c"
var helperPrefix = "lynk-data-"

func (j *job) volume(ctx context.Context, dir string, write bool, in io.Reader, out io.Writer, args ...string) (result error) {
	if !filepath.IsAbs(dir) || strings.ContainsAny(dir, ",\n") {
		return errors.New("invalid data path")
	}
	name := helperPrefix + strings.ToLower(rand.Text()[:14])
	var lease []string
	if write {
		ctx = context.WithoutCancel(ctx)
		if rec := j.record(); rec.Step != "" {
			if e := j.waitHelper(ctx, rec.Helper); e != nil {
				return e
			}
			// Docker checks bind sources when creating the container, even
			// if a surviving CLI reaches the engine long after recovery.
			permit := j.path("." + name)
			if e := os.WriteFile(permit, nil, 0600); e != nil {
				return e
			}
			defer os.Remove(permit)
			lease = []string{"--mount", "type=bind,src=" + permit + ",dst=/lynk-permit,readonly"}
			rec.Helper = name
			if e := j.mark(rec, rec.Step); e != nil {
				return e
			}
			defer func() {
				if rec := j.record(); rec.Helper == name {
					if err := j.waitHelper(ctx, name); err != nil {
						result = errors.Join(result, err)
						return
					}
					rec.Helper = ""
					result = errors.Join(result, j.mark(rec, rec.Step))
				}
			}()
		}
	}
	mount := "type=bind,src=" + dir + ",dst=/work"
	if !write {
		mount += ",readonly"
	}
	flags := []string{"run", "--rm", "--name", name, "--label", strings.TrimSuffix(helperPrefix, "-") + "=" + name, "--network", "none", "--read-only", "--security-opt", "no-new-privileges", "--mount", mount, "--workdir", "/work", "--entrypoint", "/bin/sh", "-i", volumeImage, "-ec"}
	flags = append(flags[:2], append(lease, flags[2:]...)...)
	cmd := docker.Command(ctx, j.Node, append(flags, args...)...)
	if len(args) > 0 && args[0] == "du -sb ." {
		cmd.WaitDelay = time.Second
	}
	cmd.Stdin = in
	cmd.Stdout = out
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			exit.Stderr = stderr.Bytes()
		}
		detail := commandError(j.Node, j.name, "data", err)
		if strings.Contains(strings.ToLower(stderr.String()), "input/output error") {
			return fmt.Errorf("%w: %w", detail, syscall.EIO)
		}
		return detail
	}
	if strings.Contains(stderr.String(), "Could not read original folder metadata") {
		j.Log.Warn("Could not read original folder metadata", "site", j.name)
		j.st.Text = "Could not read original folder metadata"
	}
	return nil
}
func (j *job) clearManaged(ctx context.Context) error {
	dir := j.path("data")
	if !exists(dir) {
		return nil
	}
	prepareDelete(dir)
	return j.volume(ctx, dir, true, nil, nil, `find . -mindepth 1 -maxdepth 1 -exec rm -rf -- {} +; chmod 700 .; chown 0:0 .`)
}
func (j *job) volumeSize(ctx context.Context, dir string) (int64, error) {
	var b bytes.Buffer
	if e := j.volume(ctx, dir, false, nil, &b, `du -sb .`); e != nil {
		return 0, e
	}
	var size int64
	_, e := fmt.Fscan(&b, &size)
	return size, e
}

func (j *job) volumeList(ctx context.Context, dir string, sub ...string) ([]entry, error) {
	var b bytes.Buffer
	mount := dir
	prefix := ""
	for _, v := range sub {
		prefix = "cd " + v + "; "
		dir = filepath.Join(dir, v)
	}
	var input io.Reader
	var skipped []entry
	find := "find . -printf '%P"
	if j.omit != nil && len(sub) == 0 {
		desktop, e := j.desktop(ctx, dir)
		if e != nil {
			return nil, e
		}
		if desktop {
			input, skipped, e = desktopPaths(ctx, dir, j.omit)
			if e != nil {
				return nil, e
			}
			find = "find -files0-from - -maxdepth 0 -printf '%p"
		}
	}
	err := j.volume(ctx, mount, false, input, &b, prefix+"stat -f -c %t .; "+find+`\0%y\0%m\0%U\0%G\0%s\0%T@\0%C@\0%l\0%D:%i\0%n\0%b\0'`)
	if err != nil {
		return nil, err
	}
	fs, _ := b.ReadString('\n')
	list := make([]entry, 0, bytes.Count(b.Bytes(), []byte{0})/12)
	for b.Len() > 0 {
		var fields [12]string
		for i := range fields {
			raw, e := b.ReadString(0)
			if e != nil {
				return nil, e
			}
			fields[i] = strings.TrimSuffix(raw, "\x00")
		}
		v := entry{Path: fields[0], Type: fields[1], Mode: fields[2], Owner: fields[3] + ":" + fields[4], Time: fields[6], Changed: fields[7], Link: fields[8]}
		if v.Path == "" {
			v.Path = "."
		}
		switch v.Type {
		case "f":
			if v.Size, err = strconv.ParseInt(fields[5], 10, 64); err != nil {
				return nil, err
			}
			blocks, e := strconv.ParseInt(fields[11], 10, 64)
			if e != nil {
				return nil, e
			}
			v.Space = min(v.Size, blocks*512)
			if fields[10] != "1" {
				v.Group = fields[9]
			}
		case "d", "l":
		default:
			if len(sub) > 0 {
				return nil, fmt.Errorf("unexpected special file %s", v.Path)
			}
		}
		list = append(list, v)
	}
	if desktopFS(fs) {
		if err := hostAttrs(dir, list); err != nil {
			return nil, err
		}
		list = append(list, skipped...)
	}
	return list, nil
}
func (j *job) volumePack(ctx context.Context, dir string, list []*entry, w io.Writer) error {
	var paths bytes.Buffer
	for _, v := range list {
		paths.WriteString(v.Path)
		paths.WriteByte(0)
	}
	return j.volume(ctx, dir, false, &paths, w, `tar -b 1 --format=posix --sparse --xattrs --acls --numeric-owner --no-recursion --null -cf - -T -`)
}

func (j *job) emptyVolume(ctx context.Context, path string, folders ...map[string]string) error {
	if !exists(path) {
		return nil
	}
	if len(folders) > 0 {
		for _, v := range folders[0] {
			if strings.HasPrefix(v, path+"/") {
				list, e := j.volumeList(ctx, path)
				if e != nil {
					return e
				}
				for _, ent := range list {
					if ent.Path == "." || strings.HasPrefix(ent.Path, ".lynk-before-") {
						continue
					}
					p := filepath.Join(path, ent.Path)
					ok := false
					for _, d := range folders[0] {
						if d != path && (d == p || strings.HasPrefix(d, p+"/") || strings.HasPrefix(p, d+"/")) && strings.HasPrefix(d, path+"/") {
							ok = true
							break
						}
					}
					if !ok {
						return fmt.Errorf("%s must be empty before a move", path)
					}
				}
				return nil
			}
		}
	}
	if err := j.volume(ctx, path, false, nil, nil, `test -z "$(find . -mindepth 1 -maxdepth 1 ! -name '.lynk-before-*' -print -quit)"`); err != nil {
		return fmt.Errorf("%s must be empty before a move", path)
	}
	return nil
}

// Fence a client orphaned between exec and container creation. If it
// won the name, remove its container and try again. The reservation
// expires by itself if recovery also crashes.
func (j *job) reserveHelper(ctx context.Context, name string) (func(), error) {
	if name == "" {
		return func() {}, nil
	}
	if !strings.HasPrefix(name, helperPrefix) || filepath.Base(name) != name {
		return nil, errors.New("invalid helper name")
	}
	if e := os.Remove(j.path("." + name)); e != nil && !os.IsNotExist(e) {
		return nil, e
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for {
		if e := j.waitHelper(ctx, name); e != nil {
			return nil, e
		}
		id, e := docker.Output(ctx, j.Node, "run", "--rm", "-d", "--name", name, "--label", strings.TrimSuffix(helperPrefix, "-")+"="+name, "--network", "none", "--read-only", "--entrypoint", "/bin/sleep", volumeImage, "600")
		if e == nil {
			return func() { _, _ = docker.Output(context.Background(), j.Node, "rm", "-f", id) }, nil
		}
		if !strings.Contains(e.Error(), "already in use") {
			return nil, e
		}
		select {
		case <-ctx.Done():
			return nil, e
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (j *job) waitHelper(ctx context.Context, name string) error {
	if name == "" {
		return nil
	}
	if !strings.HasPrefix(name, helperPrefix) {
		return errors.New("unrecognized helper")
	}
	out, e := docker.Output(ctx, j.Node, "ps", "-aq", "--no-trunc", "--filter", "name=^/"+name+"$", "--filter", "label="+strings.TrimSuffix(helperPrefix, "-")+"="+name)
	if e != nil || out == "" {
		return e
	}
	if _, e = docker.Output(ctx, j.Node, "rm", "-f", out); e == nil || strings.Contains(e.Error(), "No such") {
		return nil
	}
	if !strings.Contains(e.Error(), "already in progress") {
		return e
	}
	// Docker is removing it by itself (--rm). Nothing may touch the data before it is gone.
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for {
		left, err := docker.Output(ctx, j.Node, "ps", "-aq", "--no-trunc", "--filter", "id="+out)
		if err == nil && left == "" {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(e, err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (j *job) compareContents(ctx context.Context, s Site, snap, prev snapshot) error {
	for k, list := range snap.Folders {
		old := make(map[string]*entry, len(prev.Folders[k]))
		for i := range prev.Folders[k] {
			v := &prev.Folders[k][i]
			old[v.Path] = v
		}
		var names bytes.Buffer
		var dir string
		var desktop bool
		for i, v := range list {
			p := old[v.Path]
			if p != nil && v.Type == "f" && v.Changed != p.Changed && p.Content != "" && v.Size == p.Size && v.Mode == p.Mode && v.Time == p.Time && v.Owner == p.Owner {
				if !snap.Docker {
					f, err := os.OpenInRoot(j.folders(s, false)[k], v.Path)
					if err != nil {
						return err
					}
					h := sha256.New()
					_, err = io.Copy(h, f)
					f.Close()
					if err != nil {
						return err
					}
					list[i].Content = fmt.Sprintf("%x", h.Sum(nil))
					continue
				}
				if p.Linux || p.UserAttrs != v.UserAttrs {
					continue
				}
				if dir == "" {
					dir = j.folders(s, false)[k]
					var err error
					desktop, err = j.desktop(ctx, dir)
					if err != nil {
						return err
					}
				}
				// Desktop inventory already captured user attributes. A raw
				// listing also sees Docker's private ownership attribute.
				if !desktop {
					if n, e := unix.Listxattr(filepath.Join(dir, v.Path), nil); e != nil || n > 0 {
						continue
					}
				}
				names.WriteString("./" + v.Path)
				names.WriteByte(0)
			}
		}
		if names.Len() == 0 {
			continue
		}
		var sums bytes.Buffer
		if e := j.volume(ctx, dir, false, &names, &sums, "xargs -0 sha256sum -z"); e != nil {
			return e
		}
		hashes := map[string]string{}
		for sums.Len() > 0 {
			line, e := sums.ReadString(0)
			if e != nil || len(line) < 69 {
				return errors.New("cannot compare file contents")
			}
			hashes[line[68:len(line)-1]] = line[:64]
		}
		for i, v := range list {
			list[i].Content = hashes[v.Path]
		}
	}
	return nil
}
