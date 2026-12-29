// Package made keeps what is made out of documents so that people can see them and agents can read them: pictures of
// pages, the cells of sheets, the words. A program of its own makes it, ../../../convert, in a container without a network.
// All of it can be made again, so it isn't part of a backup, and what nobody opened for two months goes away. When a
// document is deleted for good, the store takes away what was made out of it too.
package made

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Version goes up when the program makes something else out of the same document: everything is made again then.
const Version = 3

const (
	largest   = 200 << 20 // a document
	mostFiles = 3000      // of a result
	mostBytes = 400 << 20
	mostWait  = 1000
	patience  = 170 * time.Second // the program ends itself before that
	unused    = 60 * 24 * time.Hour
)

// ErrNotNow: it could not even be tried, for example because the container is missing.
var ErrNotNow = errors.New("documents can't be made visible right now")

// Of names one document: some bytes in a space, and what kind of file they are said to be.
type Of struct{ Space, Digest, Ext string }

// Facts are what every result says about itself in made.json. Kind is pages, slides, sheet, picture, media, or no: then
// Why is password, broken, large or empty.
type Facts struct {
	Kind string `json:"kind"`
	Why  string `json:"why"`
}

type Maker struct {
	Open  func(space, digest string) (*os.File, error)
	Done  func(of Of) // something new is there
	Full  func() bool // no room on the disk
	run   func(context.Context, string) *exec.Cmd
	ready func() bool // the program: run EXT < document > result.tar
	dir   string      // DIR/VERSION/SPACE/ab/HASH-EXT/
	on    context.Context

	mu    sync.Mutex
	queue []*job // what someone waits for comes first
	jobs  map[Of]*job
	wake  chan struct{}
	slot  chan struct{}
	rest  time.Time // the program itself doesn't work: not again before this
}

type job struct {
	of     Of
	urgent bool
	done   chan struct{}
	err    error
}

// New starts the one worker, which stops with ctx. Without a program, nothing is made and Kind says so.
func New(ctx context.Context, dir string, run func(context.Context, string) *exec.Cmd, ready func() bool) *Maker {
	m := &Maker{slot: make(chan struct{}, 1), run: run, ready: ready, dir: filepath.Join(dir, fmt.Sprint(Version)), on: ctx, jobs: map[Of]*job{}, wake: make(chan struct{}, 1)}
	if olds, err := os.ReadDir(dir); err == nil {
		for _, d := range olds {
			if d.Name() != fmt.Sprint(Version) {
				os.RemoveAll(filepath.Join(dir, d.Name()))
			}
		}
	}
	m.care()
	if run != nil {
		go m.work()
	}
	return m
}

func (m *Maker) On() bool { return m != nil && m.run != nil && m.ready() }

func (m *Maker) at(of Of) string {
	name, hash, _ := strings.Cut(of.Digest, ":")
	if name != "sha256" || len(hash) != 64 || !plain.MatchString(of.Ext) {
		return filepath.Join(m.dir, "none")
	}
	return filepath.Join(m.dir, of.Space, hash[:2], hash+"-"+of.Ext)
}

var plain = regexp.MustCompile(`^[a-z0-9]{1,8}$`)

// Facts says what became of a document, if it was made visible already.
func (m *Maker) Facts(of Of) (f Facts, ok bool) {
	b, err := os.ReadFile(filepath.Join(m.at(of), "facts"))
	ok = err == nil && json.Unmarshal(b, &f) == nil
	return f, ok
}

// Part opens one file of a result: made.json, text or a picture.
func (m *Maker) Part(of Of, name string) (*os.File, error) {
	if !partName.MatchString(name) {
		return nil, fs.ErrNotExist
	}
	dir := m.at(of)
	f, err := os.Open(filepath.Join(dir, name))
	if st, e := os.Stat(dir); err == nil && e == nil && time.Since(st.ModTime()) > 24*time.Hour {
		os.Chtimes(dir, time.Now(), time.Now()) // it is in use
	}
	return f, err
}

func (m *Maker) Read(of Of, name string) ([]byte, error) {
	f, err := m.Part(of, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// Want asks for something ahead of time. It is made when nothing else is to do.
func (m *Maker) Want(of Of) {
	if m.On() {
		m.ask(of, false)
	}
}

// Wait is for someone who needs it now. It makes sure the result is there, or says that it can't be had.
func (m *Maker) Wait(ctx context.Context, of Of) (Facts, error) {
	if f, ok := m.Facts(of); ok {
		return f, nil
	}
	if !m.On() {
		return Facts{}, ErrNotNow
	}
	j := m.ask(of, true)
	select {
	case <-j.done:
	case <-ctx.Done():
		return Facts{}, ctx.Err()
	}
	f, ok := m.Facts(of)
	if !ok && j.err == nil {
		return f, ErrNotNow
	}
	return f, j.err
}

func (m *Maker) ask(of Of, urgent bool) *job {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[of]
	if j == nil {
		j = &job{of: of, done: make(chan struct{})}
		if _, ok := m.Facts(of); ok || !urgent && len(m.queue) >= mostWait {
			close(j.done)
			return j
		}
		m.jobs[of], m.queue = j, append(m.queue, j)
	}
	j.urgent = j.urgent || urgent
	select {
	case m.wake <- struct{}{}:
	default:
	}
	return j
}

func (m *Maker) next() *job {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.queue) == 0 {
		return nil
	}
	n := max(0, slices.IndexFunc(m.queue, func(j *job) bool { return j.urgent }))
	j := m.queue[n]
	m.queue = slices.Delete(m.queue, n, n+1)
	return j
}

func (m *Maker) work() {
	rarely := time.NewTicker(12 * time.Hour)
	defer rarely.Stop()
	for {
		j := m.next()
		if j == nil {
			select {
			case <-m.wake:
				continue
			case <-rarely.C:
				m.slot <- struct{}{}
				m.care()
				<-m.slot
				continue
			case <-m.on.Done():
				return
			}
		}
		j.err = m.make(j.of)
		m.mu.Lock()
		delete(m.jobs, j.of)
		m.mu.Unlock()
		close(j.done)
		if m.on.Err() != nil {
			return
		}
		if j.err == nil && m.Done != nil {
			m.Done(j.of)
		}
	}
}

func (m *Maker) acquire(ctx context.Context) error {
	select {
	case m.slot <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-m.on.Done():
		return m.on.Err()
	}
	if !m.On() || time.Now().Before(m.rest) || m.Full != nil && m.Full() {
		<-m.slot
		return ErrNotNow
	}
	return nil
}

// make runs the program once and keeps what comes out, also that nothing does.
func (m *Maker) make(of Of) error {
	if err := m.acquire(m.on); err != nil {
		return err
	}
	defer func() { <-m.slot }()
	in, err := m.Open(of.Space, of.Digest)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(m.dir, "new-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	no := func(why string) Facts {
		os.RemoveAll(tmp)
		os.Mkdir(tmp, 0o700)
		b, _ := json.Marshal(Facts{"no", why})
		os.WriteFile(filepath.Join(tmp, "made.json"), b, 0o600)
		return Facts{"no", why}
	}
	facts, began := Facts{}, time.Now()
	if st, err := in.Stat(); err != nil {
		return err
	} else if st.Size() > largest {
		facts = no("large")
	} else if facts, err = m.runOnce(m.on, of, in, tmp); err != nil {
		if m.on.Err() != nil {
			return m.on.Err()
		}
		code := -1
		if x := (*exec.ExitError)(nil); errors.As(err, &x) {
			code = x.ExitCode()
		}
		slog.Warn("a document was not made visible", "digest", of.Digest, "kind", of.Ext, "seconds", int(time.Since(began).Seconds()), "error", err)
		switch code {
		case -1, 125, 126, 127: // the container could not start: nothing is known about the document
			m.rest = time.Now().Add(time.Minute)
			return ErrNotNow
		case 1:
			facts = no("broken")
		default: // out of time or memory
			facts = no("large")
		}
	}
	b, _ := json.Marshal(facts)
	if err := os.WriteFile(filepath.Join(tmp, "facts"), b, 0o600); err != nil {
		return err
	}
	to := m.at(of)
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	os.RemoveAll(to)
	if err := os.Rename(tmp, to); err != nil {
		return err
	}
	o, err := m.Open(of.Space, of.Digest)
	if err != nil { // deleted for good while this was at it
		return errors.Join(err, os.RemoveAll(to))
	}
	return o.Close()
}

func (m *Maker) runOnce(parent context.Context, of Of, in io.Reader, to string) (facts Facts, err error) {
	ctx, stop := context.WithTimeout(parent, patience)
	defer stop()
	c := m.run(ctx, of.Ext)
	if c == nil {
		return facts, ErrNotNow
	}
	c.Cancel = func() error { return c.Process.Signal(syscall.SIGTERM) } // so that it can take its container along
	c.WaitDelay = 10 * time.Second
	c.Stdin = in
	said := &tail{}
	c.Stderr = said
	out, err := c.StdoutPipe()
	if err != nil {
		return facts, err
	}
	if err := c.Start(); err != nil {
		return facts, err
	}
	facts, bad := unpack(out, to)
	if bad != nil {
		stop()
	}
	io.Copy(io.Discard, out)
	if err := c.Wait(); err != nil {
		return facts, fmt.Errorf("%w: %s", err, said)
	}
	return facts, bad
}

var partName = regexp.MustCompile(`^(made\.json|text|[a-z0-9-]{1,40}\.webp)$`)

// unpack trusts nothing about the names and sizes in it: it comes from a program that has read something hostile.
func unpack(r io.Reader, to string) (facts Facts, err error) {
	left := int64(mostBytes)
	z := tar.NewReader(r)
	for n := 0; ; n++ {
		h, err := z.Next()
		if err == io.EOF {
			break
		} else if err != nil {
			return facts, err
		}
		if n >= mostFiles || h.Typeflag != tar.TypeReg || !partName.MatchString(h.Name) || h.Size > left {
			return facts, fmt.Errorf("a result with a part that does not belong there: %q", h.Name[:min(len(h.Name), 80)])
		}
		left -= h.Size
		f, err := os.OpenFile(filepath.Join(to, h.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return facts, err
		}
		_, err = io.Copy(f, z)
		if err := errors.Join(err, f.Close()); err != nil {
			return facts, err
		}
	}
	b, err := os.ReadFile(filepath.Join(to, "made.json"))
	if err != nil {
		return facts, err
	}
	if err := json.Unmarshal(b, &facts); err != nil || !slices.Contains([]string{"pages", "slides", "sheet", "picture", "media", "no"}, facts.Kind) {
		return facts, errors.New("a result that says nothing about itself")
	}
	return facts, nil
}

// tail keeps the end of what a program complains about.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	t.b = t.b[max(0, len(t.b)-600):]
	return len(p), nil
}

func (t *tail) String() string { return string(bytes.TrimSpace(t.b)) }

// care lets go of what nobody has looked at for a long time, and of what an interrupted run left behind.
func (m *Maker) care() {
	all, _ := filepath.Glob(filepath.Join(m.dir, "*", "??", "*"))
	left, _ := filepath.Glob(filepath.Join(m.dir, "new-*"))
	previews, _ := filepath.Glob(filepath.Join(m.dir, "preview-*"))
	left = append(left, previews...)
	for _, d := range all {
		if st, err := os.Stat(d); err == nil && time.Since(st.ModTime()) > unused {
			os.RemoveAll(d)
		}
	}
	for _, d := range left {
		os.RemoveAll(d)
	}
}

// Preview renders a folder received as a tar stream. The result stays in memory only.
func (m *Maker) Preview(in io.Reader) (map[string][]byte, error) {
	return m.PreviewContext(m.on, func(w io.Writer) error { _, err := io.Copy(w, in); return err })
}

func (m *Maker) PreviewContext(ctx context.Context, write func(io.Writer) error) (map[string][]byte, error) {
	if err := m.acquire(ctx); err != nil {
		return nil, err
	}
	defer func() { <-m.slot }()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(m.on, cancel)()
	if err := os.MkdirAll(m.dir, 0700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(m.dir, "preview-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in, pipe := io.Pipe()
	defer in.Close()
	go func() { pipe.CloseWithError(write(pipe)) }()
	if _, err := m.runOnce(ctx, Of{Ext: "preview"}, in, dir); err != nil {
		var exit *exec.ExitError
		if ctx.Err() == nil && (!errors.As(err, &exit) || exit.ExitCode() >= 125 && exit.ExitCode() <= 127) {
			m.rest = time.Now().Add(time.Minute)
			return nil, ErrNotNow
		}
		return nil, err
	}
	out := map[string][]byte{}
	for _, name := range []string{"picture", "desktop", "mobile"} {
		b, e := os.ReadFile(filepath.Join(dir, name+".webp"))
		if e != nil {
			return nil, e
		}
		out[name] = b
	}
	return out, nil
}
