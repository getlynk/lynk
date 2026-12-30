package node

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/settings"
)

// Retry is the pause before a lost machine is tried again. Tests make it short.
var Retry = 5 * time.Second

// Shutdown is how long Serve waits for open requests after ctx ends. Tests make it short.
var Shutdown = 5 * time.Second

// CloseOnShutdown cuts requests that are still open after Shutdown. Tests set it; production leaves it false.
var CloseOnShutdown bool

// Look is what a machine tells about itself. Each module adds a part, under its own name.
type Look struct {
	Hub     string                     `json:"hub"`
	Term    uint64                     `json:"term"`
	Machine string                     `json:"machine"`
	Version string                     `json:"version"`
	Rev     string                     `json:"rev"` // of the settings it works from
	At      time.Time                  `json:"at"`
	Away    bool                       `json:"away,omitempty"` // it does not answer now; the rest is what it said last
	Parts   map[string]json.RawMessage `json:"parts"`
}

// Part reads what a module told. False if that machine has not told it.
func (l Look) Part(name string, into any) bool {
	b, ok := l.Parts[name]
	return ok && json.Unmarshal(b, into) == nil
}

// Daemon runs on every machine. Modules hook into it before Serve: paths for other machines, a part of what this machine
// tells, and work in the background.
type Daemon struct {
	*Node
	Mux   *http.ServeMux // for other machines; each request had the network key
	Log   *slog.Logger
	tasks []func(context.Context)

	mu        sync.Mutex
	look      Look
	changed   chan struct{} // closed when something new is in look or in the settings
	seen      map[string]Look
	writes    gate
	saving    sync.Mutex // on the hub: one save after the other, up to here
	Restart   func()
	role      sync.Mutex
	switching bool
	startup   error
	own       []own
}

func NewDaemon(n *Node) *Daemon {
	d := &Daemon{Node: n, Mux: http.NewServeMux(), Log: slog.Default(), changed: make(chan struct{}), seen: map[string]Look{}}
	d.startup = n.finishSwitch()
	if _, err := os.Stat(n.Data("hub-conflict")); err == nil && n.IsHub() {
		d.writes.closed = true
	}
	if _, err := os.Stat(d.pauseMark()); err == nil || d.startup != nil {
		d.writes.closed = true
	}
	d.look = Look{Machine: n.Name, Version: Version, Parts: map[string]json.RawMessage{}}
	n.OnChange(func(_, f settings.Files) {
		d.mu.Lock()
		d.look.Rev, d.look.Hub, d.look.Term = f.Rev, f.Network().Hub, f.Network().Term
		d.mu.Unlock()
		d.Changed()
	})
	d.Mux.HandleFunc("POST /term", d.receiveTerm)
	d.Every("hub term", 6*Retry, d.discover)
	d.Mux.HandleFunc("GET /settings", d.getSettings)
	d.Mux.HandleFunc("PUT /settings", d.putSettings)
	d.Mux.HandleFunc("GET /look", d.getLook)
	d.Mux.HandleFunc("GET /looks", func(w http.ResponseWriter, r *http.Request) { Reply(w, d.Looks()) })
	d.Mux.HandleFunc("POST /run", d.run)
	return d
}

// Own answers one exact path before the general guard, to who has this token and nobody else: not even the network key opens it.
func (d *Daemon) Own(method, path, token string, h http.HandlerFunc) {
	d.own = append(d.own, own{method, path, token, h})
}

type own struct {
	method, path, token string
	handler             http.HandlerFunc
}

// Go does something in the background for as long as the daemon runs.
func (d *Daemon) Go(f func(context.Context)) { d.tasks = append(d.tasks, f) }

// Every does something now and then again after each pause. An error is logged once until it changes.
func (d *Daemon) Every(name string, pause time.Duration, f func(context.Context) error) {
	d.Go(func(ctx context.Context) {
		last := ""
		for {
			text := ""
			if err := f(ctx); err != nil && ctx.Err() == nil {
				text = err.Error()
			}
			if text != last && text != "" {
				d.Log.Error(name, "error", text)
			}
			last = text
			select {
			case <-ctx.Done():
				return
			case <-time.After(pause):
			}
		}
	})
}

// Tell puts a part into what this machine tells the others. Nothing is sent when it is the same as before.
func (d *Daemon) Tell(part string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	d.mu.Lock()
	same := bytes.Equal(d.look.Parts[part], b)
	if !same {
		parts := maps.Clone(d.look.Parts)
		parts[part] = b
		d.look.Parts = parts
	}
	d.mu.Unlock()
	if !same {
		d.Changed()
	}
	return nil
}

// Changed wakes everyone who waits for news.
func (d *Daemon) Changed() {
	d.mu.Lock()
	close(d.changed)
	d.changed = make(chan struct{})
	d.mu.Unlock()
}

// News is closed at the next change.
func (d *Daemon) News() <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.changed
}

// Looks is what every machine told last. Complete on the hub only; see Node.Looks for the others.
func (d *Daemon) Looks() map[string]Look {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := maps.Clone(d.seen)
	own := d.look
	own.At = time.Now()
	out[d.Name] = own
	return out
}

// Looks asks the hub what every machine told last. When the hub is away, it asks the machines themselves.
func (n *Node) Looks(ctx context.Context) (map[string]Look, error) {
	out := map[string]Look{}
	quick, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	if n.JSON(quick, n.hubAt(), http.MethodGet, "/looks", nil, &out) == nil {
		return out, nil
	}
	clear(out)
	var wait sync.WaitGroup
	var mu sync.Mutex
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	for _, m := range n.Settings().Names("machines") {
		wait.Go(func() {
			l := Look{Machine: m, Away: true}
			if n.JSON(ctx, m, http.MethodGet, "/look", nil, &l) == nil {
				l.Away = false
			}
			mu.Lock()
			out[m] = l
			mu.Unlock()
		})
	}
	wait.Wait()
	return out, nil
}

// Serve runs until ctx ends.
func (d *Daemon) Serve(ctx context.Context) error {
	if d.startup != nil {
		return d.startup
	}
	if d.IsHub() {
		if err := d.reload(ctx); err != nil {
			return fmt.Errorf("the settings can't be read: %w", err)
		}
	} else {
		d.Go(d.follow)
	}
	f := d.Settings()
	if err := d.unpack(f); err != nil {
		return err
	}
	d.mu.Lock()
	d.look.Rev, d.look.Hub, d.look.Term = f.Rev, f.Network().Hub, f.Network().Term
	d.mu.Unlock()
	for _, call := range d.onChange {
		call(settings.Files{}, f)
	}
	if d.IsHub() {
		// Check for recovery on a peer before exposing the old writer.
		if err := d.discover(ctx); err != nil {
			return err
		}
		d.Go(d.watchAll)
		d.Every("settings", time.Minute, d.reload) // if a save could not finish here
	}

	handler := d.guard(d.Mux)
	failed := make(chan error, 1)
	servers := []*http.Server{}
	listen := func(at string, must bool) {
		s := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
		servers = append(servers, s)
		go func() {
			for ctx.Err() == nil {
				l, err := net.Listen("tcp", at)
				if err == nil {
					err = s.Serve(l)
				}
				if errors.Is(err, http.ErrServerClosed) {
					return
				}
				if must {
					failed <- fmt.Errorf("can't listen on %s: %w", at, err)
					return
				}
				select { // Tailscale may come up later than we do
				case <-ctx.Done():
				case <-time.After(Retry):
				}
			}
		}()
	}
	own := withPort(d.Me().Address)
	local := localAddress(d.Me().Address)
	listen(local, true)
	if own != local && d.Me().Address != "" {
		listen(own, false)
	}
	var wait sync.WaitGroup
	for _, t := range d.tasks {
		wait.Go(func() { t(ctx) })
	}
	d.Log.Info("ready", "machine", d.Name, "hub", d.IsHub(), "version", Version)
	var err error
	select {
	case <-ctx.Done():
	case err = <-failed:
	}
	last, cancel := context.WithTimeout(context.WithoutCancel(ctx), Shutdown)
	defer cancel()
	for _, s := range servers {
		if s.Shutdown(last) != nil && CloseOnShutdown {
			_ = s.Close()
		}
	}
	if err != nil {
		return err
	}
	done := make(chan struct{})
	go func() { wait.Wait(); close(done) }()
	select {
	case <-done:
	case <-last.Done():
	}
	return nil
}

func (d *Daemon) guard(next http.Handler) http.Handler {
	want := []byte("Bearer " + d.Key)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, o := range d.own {
			if r.URL.Path == o.path {
				if r.Method != o.method || r.URL.EscapedPath() != o.path || o.token == "" || d.Key == "" ||
					len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+o.token)) != 1 {
					http.Error(w, "this is for the machines of the network", http.StatusUnauthorized)
					return
				}
				o.handler(w, r)
				return
			}
		}
		if d.Key == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			http.Error(w, "this is for the machines of the network", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Reply sends JSON.
func Reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// ---- settings ----------------------------------------------------------------

func (d *Daemon) reload(ctx context.Context) error {
	d.saving.Lock()
	defer d.saving.Unlock()
	r, err := d.Repo()
	if err != nil {
		return err
	}
	f, err := r.Load(ctx)
	if err != nil {
		return err
	}
	return d.adopt(f)
}

// getSettings answers at once, or with ?after=REV when there is a newer revision, or after a while with the same.
func (d *Daemon) getSettings(w http.ResponseWriter, r *http.Request) {
	end := time.After(50 * time.Second)
	for {
		news := d.News()
		f := d.Settings()
		if after := r.FormValue("after"); after == "" || after != f.Rev {
			Reply(w, f)
			return
		}
		select {
		case <-news:
		case <-end:
			Reply(w, f)
			return
		case <-r.Context().Done():
			return
		}
	}
}

func (d *Daemon) putSettings(w http.ResponseWriter, r *http.Request) {
	var c settings.Change
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&c); err != nil {
		Reject(w, err, http.StatusBadRequest)
		return
	}
	repo, err := d.Repo()
	if err != nil {
		Reject(w, err, http.StatusMisdirectedRequest)
		return
	}
	end, err := d.BeginWrite()
	if err != nil {
		Reject(w, err, http.StatusServiceUnavailable)
		return
	}
	defer end()
	if raw, ok := c.Files["network.yaml"]; ok {
		var net settings.Network
		now := d.Settings().Network()
		if err := settings.Decode(raw, &net); err != nil {
			http.Error(w, "network.yaml: "+err.Error(), http.StatusUnprocessableEntity)
			return
		} else if net.Hub != now.Hub || net.Term != now.Term {
			Reject(w, Fix("move_hub", "the hub is "+now.Hub+". Move it with: lynk admin hub MACHINE", "lynk admin hub MACHINE", true), http.StatusUnprocessableEntity)
			return
		}
	}
	d.saving.Lock()
	defer d.saving.Unlock()
	f, err := repo.Save(context.WithoutCancel(r.Context()), c)
	var conflict *settings.Conflict
	if errors.As(err, &conflict) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(conflict)
		return
	} else if err != nil {
		if strings.Contains(err.Error(), "No space left on device") {
			err = Fix("disk_full", "nothing was saved. The disk of the hub "+d.Name+" is full", "lynk machine clean --dry-run --on "+d.Name, false)
		}
		Reject(w, err, http.StatusUnprocessableEntity)
		return
	}
	if err := d.adopt(f); err != nil {
		http.Error(w, "saved, but the hub could not put it to use yet: "+err.Error(), http.StatusInternalServerError)
		return
	}
	Reply(w, f)
}

// follow keeps the copy of the settings up to date on every machine but the hub.
func (d *Daemon) follow(ctx context.Context) {
	for ctx.Err() == nil {
		var f settings.Files
		c, cancel := context.WithTimeout(ctx, 70*time.Second) // the hub answers within 50
		err := d.JSON(c, d.hubAt(), http.MethodGet, "/settings?after="+d.Settings().Rev, nil, &f)
		cancel()
		if err == nil && f.Rev != "" {
			err = d.Follow(ctx, f, false)
		}
		if err != nil {
			select {
			case <-ctx.Done():
			case <-time.After(Retry):
			}
		}
	}
}

// ---- what machines look like ---------------------------------------------------

// getLook gives one look, or with ?follow a new line whenever something changed, and one every 20 seconds as a sign of life.
func (d *Daemon) getLook(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	out := json.NewEncoder(w)
	for {
		news := d.News()
		if err := out.Encode(d.Looks()[d.Name]); err != nil || !r.URL.Query().Has("follow") {
			return
		}
		_ = http.NewResponseController(w).Flush()
		select {
		case <-r.Context().Done():
			return
		case <-news:
			select { // several parts often change together
			case <-r.Context().Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
		case <-time.After(20 * time.Second):
		}
	}
}

// watchAll keeps a line open to every machine, on the hub.
func (d *Daemon) watchAll(ctx context.Context) {
	if b, err := os.ReadFile(d.State("looks.json")); err == nil {
		d.mu.Lock()
		_ = json.Unmarshal(b, &d.seen)
		for k, l := range d.seen {
			l.Away = true
			d.seen[k] = l
		}
		d.mu.Unlock()
	}
	var watchers sync.WaitGroup
	defer watchers.Wait()
	following := map[string]context.CancelFunc{}
	save := time.NewTicker(time.Minute)
	defer save.Stop()
	for {
		news := d.News()
		now := map[string]bool{}
		for _, m := range d.Settings().Names("machines") {
			now[m] = true
			if m != d.Name && following[m] == nil {
				c, cancel := context.WithCancel(ctx)
				following[m] = cancel
				watchers.Go(func() { d.watchOne(c, m, 50*time.Second) })
			}
		}
		for m, cancel := range following {
			if !now[m] {
				cancel()
				delete(following, m)
				d.mu.Lock()
				delete(d.seen, m)
				d.mu.Unlock()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-news:
		case <-save.C:
			_ = WriteJSON(d.State("looks.json"), d.Looks())
		}
	}
}

func (d *Daemon) watchOne(ctx context.Context, m string, silence time.Duration) {
	for ctx.Err() == nil {
		c, cancel := context.WithCancel(ctx)
		// An asleep peer can leave TCP connected before even the first response header.
		silent := time.AfterFunc(silence, cancel)
		answer, err := d.Peer(c, m, http.MethodGet, "/look?follow", nil, nil)
		if err == nil {
			in := json.NewDecoder(answer.Body)
			for {
				var l Look
				if in.Decode(&l) != nil {
					break
				}
				silent.Reset(silence)
				l.At = time.Now()
				d.see(m, l)
			}
			answer.Body.Close()
		}
		silent.Stop()
		cancel()
		d.mu.Lock()
		l, known := d.seen[m]
		was := known && !l.Away
		l.Machine, l.Away = m, true
		if ctx.Err() == nil {
			d.seen[m] = l
		}
		d.mu.Unlock()
		if was || !known {
			d.Changed()
		}
		select {
		case <-ctx.Done():
		case <-time.After(Retry):
		}
	}
}

func (d *Daemon) see(m string, l Look) {
	d.mu.Lock()
	old := d.seen[m]
	d.seen[m] = l
	d.mu.Unlock()
	same := old.Rev == l.Rev && old.Away == l.Away && old.Version == l.Version &&
		maps.EqualFunc(old.Parts, l.Parts, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) })
	if !same {
		d.Changed()
	}
}

// ---- running commands ----------------------------------------------------------

type frameWriter struct {
	mu   *sync.Mutex
	w    http.ResponseWriter
	kind byte
}

func (f frameWriter) Write(b []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := writeFrame(f.w, f.kind, b); err != nil {
		return 0, err
	}
	return len(b), http.NewResponseController(f.w).Flush()
}

func (d *Daemon) run(w http.ResponseWriter, r *http.Request) {
	var c Call
	if err := json.Unmarshal([]byte(r.Header.Get("X-Lynk-Call")), &c); err != nil || len(c.Argv) == 0 {
		http.Error(w, "what should I run?", http.StatusBadRequest)
		return
	}
	dir := filepath.Join(d.Home, c.Dir)
	if s, err := os.Stat(dir); err != nil || !s.IsDir() {
		Reject(w, Fix("project_missing", fmt.Sprintf("%s has no ~/%s", d.Name, c.Dir), "lynk project sync --on "+d.Name, false), http.StatusNotFound)
		return
	}
	_ = http.NewResponseController(w).EnableFullDuplex()
	cmd := exec.CommandContext(r.Context(), Program(), c.Argv...)
	cmd.Dir = dir
	cmd.Env = append(d.Env(), "LYNK_BY="+c.By)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	var mu sync.Mutex
	cmd.Stdout, cmd.Stderr = frameWriter{&mu, w, frameOut}, frameWriter{&mu, w, frameErr}
	in, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		Reject(w, err, http.StatusInternalServerError)
		return
	}
	mu.Lock()
	_ = http.NewResponseController(w).Flush() // so that the caller can stop it before it says anything
	mu.Unlock()
	go func() { _, _ = io.Copy(in, r.Body); in.Close() }()
	code := 0
	err = cmd.Wait()
	if r.Context().Err() != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // whoever did not listen to the first signal
	}
	if err != nil && !(errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState.Success()) {
		code = 1
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() > 0 {
			code = exit.ExitCode()
		}
	}
	_, _ = frameWriter{&mu, w, frameExit}.Write([]byte(strconv.Itoa(code)))
}
