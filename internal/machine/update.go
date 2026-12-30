package machine

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/service"
	"github.com/getlynk/lynk/internal/telemetry"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"
)

var releases = "https://github.com/getlynk/lynk/releases"
var versionPattern = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

func newer(a, b string) bool {
	if !versionPattern.MatchString(a) || !versionPattern.MatchString(b) {
		return false
	}
	x, y := strings.Split(a[1:], "."), strings.Split(b[1:], ".")
	for i := range x {
		if x[i] != y[i] {
			return num(x[i]) > num(y[i])
		}
	}
	return false
}
func download(ctx context.Context, path string, limit int64) ([]byte, error) {
	req, e := http.NewRequestWithContext(ctx, "GET", releases+path, nil)
	if e != nil {
		return nil, e
	}
	res, e := (&http.Client{Timeout: 3 * time.Minute}).Do(req)
	if e != nil {
		return nil, errors.New("could not reach GitHub releases")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub returned %d for %s", res.StatusCode, path)
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if e != nil || int64(len(b)) > limit {
		return nil, errors.New("release download is incomplete or too large")
	}
	return b, nil
}
func release(ctx context.Context, check bool) (string, []byte, error) {
	key, e := base64.StdEncoding.DecodeString(node.PublicKey)
	if e != nil || len(key) != ed25519.PublicKeySize {
		return "", nil, errors.New("this build has no release verification key")
	}
	list, e := download(ctx, "/latest/download/checksums.txt", 1<<16)
	if e != nil {
		return "", nil, e
	}
	raw, e := download(ctx, "/latest/download/checksums.txt.sig", 1024)
	if e != nil {
		return "", nil, e
	}
	sig, e := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if e != nil || !ed25519.Verify(key, list, sig) {
		return "", nil, errors.New("the release signature does not match")
	}
	line, rows, _ := strings.Cut(string(list), "\n")
	version := strings.TrimPrefix(line, "lynk ")
	if !versionPattern.MatchString(version) || !versionPattern.MatchString(node.Version) {
		return "", nil, errors.New("not a numbered release")
	}
	if version == node.Version {
		return version, nil, nil
	}
	if !newer(version, node.Version) {
		return "", nil, errors.New("refusing an older release. Use --back to restore the previous program")
	}
	if check {
		return version, nil, nil
	}
	sums := map[string]string{}
	for l := range strings.Lines(rows) {
		a := strings.Fields(l)
		if len(a) == 2 {
			sums[a[1]] = a[0]
		}
	}
	name := "lynk-" + runtime.GOOS + "-" + runtime.GOARCH
	packed, e := download(ctx, "/download/"+version+"/"+name+".gz", 256<<20)
	if e != nil {
		return "", nil, e
	}
	if fmt.Sprintf("%x", sha256.Sum256(packed)) != sums[name+".gz"] {
		return "", nil, errors.New("download checksum mismatch")
	}
	z, e := gzip.NewReader(bytes.NewReader(packed))
	if e != nil {
		return "", nil, e
	}
	defer z.Close()
	data, e := io.ReadAll(io.LimitReader(z, 512<<20))
	if e != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != sums[name] {
		return "", nil, errors.New("program checksum mismatch")
	}
	return version, data, nil
}
func syncDir(dir string) error {
	f, e := os.Open(dir)
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}
func rollback(path string) error {
	dir := filepath.Dir(path)
	tmp, e := os.MkdirTemp(dir, ".lynk-restore-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	old := filepath.Join(tmp, "old")
	if e = os.Link(path+".previous", old); e != nil {
		return e
	}
	if e = os.Rename(old, path); e != nil {
		return e
	}
	if e = syncDir(dir); e != nil {
		return e
	}
	if e = clearPending(path); e != nil {
		return e
	}
	// The program that --back restores is the one from before the failed update again.
	if e = os.Rename(path+".older", path+".previous"); os.IsNotExist(e) {
		return nil
	}
	return e
}
func clearPending(path string) error {
	if e := os.Remove(path + ".pending"); e != nil {
		return e
	}
	return syncDir(filepath.Dir(path))
}

// The worker holds this file through the health check. The kernel drops its
// lock on a crash or reboot, so the next process can restore the old binary.
func RecoverUpdate(path string) (bool, error) {
	f, e := os.Open(path + ".pending")
	if os.IsNotExist(e) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	defer f.Close()
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e == syscall.EWOULDBLOCK {
		return false, nil
	} else if e != nil {
		return false, e
	}
	if _, e = os.Stat(path + ".pending"); os.IsNotExist(e) {
		return false, nil
	}
	return true, rollback(path)
}

// replaced says that the services run another program than the one on disk. An update restarts them itself, unless its
// worker was killed: then the program before it comes back here.
func replaced(path string, started os.FileInfo) bool {
	if _, e := RecoverUpdate(path); e != nil || started == nil {
		return false
	}
	if _, e := os.Stat(path + ".pending"); e == nil {
		return false // an update is busy
	}
	now, e := os.Stat(path)
	return e == nil && !(os.SameFile(started, now) && started.ModTime().Equal(now.ModTime()))
}

// An uninstall must not remove the program an update may need for rollback.
func lockProgram(path string) (*os.File, error) {
	parent, e := os.Open(filepath.Dir(path))
	if e != nil {
		return nil, e
	}
	if e = syscall.Flock(int(parent.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		parent.Close()
		return nil, fmt.Errorf("cannot change the installed program right now: %w", e)
	}
	if _, e = os.Stat(path + ".pending"); !os.IsNotExist(e) {
		parent.Close()
		return nil, errors.New("an earlier update has not finished")
	}
	return parent, nil
}
func swap(path string, b []byte, health func() error) error {
	dir := filepath.Dir(path)
	parent, e := lockProgram(path)
	if e != nil {
		return e
	}
	defer parent.Close()
	left, _ := filepath.Glob(filepath.Join(dir, ".lynk-update-*")) // by a worker that was killed
	for _, p := range left {
		_ = os.RemoveAll(p)
	}
	tmp, e := os.MkdirTemp(dir, ".lynk-update-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	next, old := filepath.Join(tmp, "next"), filepath.Join(tmp, "old")
	if e = node.WriteFile(next, b); e != nil {
		return e
	}
	if e = os.Chmod(next, 0700); e != nil {
		return e
	}
	if e = os.Link(path, old); e != nil {
		return e
	}
	lock, e := os.CreateTemp(tmp, "pending-")
	if e != nil {
		return e
	}
	defer lock.Close()
	if e = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); e != nil {
		return e
	}
	if e = os.Remove(path + ".older"); e != nil && !os.IsNotExist(e) {
		return e
	}
	if e = os.Link(path+".previous", path+".older"); e != nil && !os.IsNotExist(e) {
		return e
	}
	if e = os.Rename(old, path+".previous"); e != nil {
		return e
	}
	if e = syncDir(dir); e != nil {
		return e
	}
	if e = os.Link(lock.Name(), path+".pending"); e != nil {
		return e
	}
	if e = syncDir(dir); e != nil {
		return e
	}
	if e = os.Rename(next, path); e != nil {
		return errors.Join(e, clearPending(path))
	}
	if e = syncDir(dir); e == nil {
		e = health()
	}
	if e != nil {
		if err := rollback(path); err != nil {
			return errors.Join(e, err)
		}
		return errors.Join(fmt.Errorf("restored the previous program: %w", e), health())
	}
	_ = os.Remove(path + ".older")
	return clearPending(path)
}
func restart(n *node.Node, path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	expected, ok := probe(ctx, path, "--version")
	if !ok {
		return errors.New("the new program cannot start")
	}
	for _, k := range []string{"lynk", "lynk-gateway"} {
		if e := service.Restart(ctx, k); e != nil {
			return e
		}
	}
	for {
		select {
		case <-ctx.Done():
			return errors.New("services did not become healthy")
		case <-time.After(time.Second):
		}
		var l node.Look
		gateway, e := service.Look(ctx, "lynk-gateway")
		version, _ := os.ReadFile(n.State("gateway-version"))
		if e == nil && gateway.Running && "lynk "+string(version) == expected && n.JSON(ctx, n.Name, "GET", "/look", nil, &l) == nil && "lynk "+l.Version == expected && l.Machine == n.Name {
			return nil
		}
	}
}

// storeOpens finds a hub that runs without its store. An older program refuses the database of a newer one, but serves
// the rest as if nothing were wrong.
func storeOpens(ctx context.Context, n *node.Node) error {
	if !n.IsHub() {
		return nil
	}
	answer, e := n.Peer(ctx, n.Name, "GET", "/artifact/api/now", nil, nil)
	if e == nil {
		answer.Body.Close()
	}
	if failed := (*node.Failed)(nil); errors.As(e, &failed) && failed.Status == http.StatusNotFound {
		return errors.New("the earlier program cannot open the database of this hub, which a later one has changed")
	}
	return nil
}
func update(c *cli.Ctx) error {
	if c.Has("--back") && c.Has("--check") {
		return errors.New("choose either --check or --back")
	}
	n := c.Node
	if c.Has("--all") {
		for _, name := range n.Settings().Names("machines") {
			if name == n.Name {
				continue
			}
			c.Say("%s", name)
			if c.Has("--check") {
				code, e := n.Run(c, name, node.Call{Argv: []string{"admin", "update", "--check"}, By: c.By}, nil, c.Out, c.Log)
				if code == 0 && e == nil {
					continue
				}
			} else if msg, e := remoteUpdate(c, n, name, c.Has("--back")); e == nil {
				c.Say("%s", msg)
				continue
			} else {
				c.Say("%s", e)
			}
			c.Attention()
			c.Next("lynk machine doctor "+name, "Check "+name+".", false)
		}
	}
	if !c.Has("--check") && c.Text("id") == "" {
		id, e := startWorker(n, c.Has("--back"))
		if e != nil {
			return e
		}
		for {
			var result updateResult
			if readJSON(n.State("updates", id), &result) && result.Done {
				if result.Error != "" {
					return errors.New(result.Error)
				}
				c.Say("%s", result.Text)
				c.Set("version", result.Version)
				return nil
			}
			select {
			case <-c.Done():
				return c.Err()
			case <-time.After(time.Second):
			}
		}
	}
	var data []byte
	var e error
	var version string
	path := node.Program()
	if c.Has("--back") {
		if data, e = os.ReadFile(path + ".previous"); os.IsNotExist(e) {
			e = errors.New("there is no earlier program on this machine")
		}
		version = "previous"
	} else {
		version, data, e = release(c, c.Has("--check"))
	}
	if e != nil {
		return e
	}
	c.Set("version", version)
	if data == nil {
		c.Say("Installed %s · latest %s", node.Version, version)
		return nil
	}
	if !filepath.IsAbs(path) {
		return errors.New("cannot find installed program")
	}
	end, err := afterSites(c, n)
	if err != nil {
		return err
	}
	defer end()
	health := func() error {
		if e := restart(n, path); e != nil || !c.Has("--back") {
			return e
		}
		return storeOpens(c, n)
	}
	if e = swap(path, data, health); e != nil {
		return e
	}
	telemetry.Count(n, "update", nil)
	if c.Has("--back") {
		if v, ok := probe(c, path, "--version"); ok {
			version = strings.TrimPrefix(v, "lynk ")
			c.Set("version", version)
		}
	}
	c.Say("Installed %s on %s", version, n.Name)
	return nil
}

// An update stops the daemon serving /run. Use a detached child and collect its result after the restart.
type updateResult struct {
	ID, Text, Error, Version string
	Done                     bool
}

func updateHandlers(d *node.Daemon) {
	d.Mux.HandleFunc("POST /machine/update", func(w http.ResponseWriter, r *http.Request) {
		key, e := startWorker(d.Node, r.URL.Query().Has("back"))
		if e != nil {
			http.Error(w, "cannot start update", 500)
			return
		}
		node.Reply(w, updateResult{ID: key})
	})
	d.Mux.HandleFunc("GET /machine/update/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !validUpdateID(id) {
			http.NotFound(w, r)
			return
		}
		var result updateResult
		readJSON(d.State("updates", id), &result)
		node.Reply(w, result)
	})
}
func startWorker(n *node.Node, back bool) (string, error) {
	var id [16]byte
	rand.Read(id[:])
	key := hex.EncodeToString(id[:])
	args := []string{"admin", "update-worker", key}
	if back {
		args = append(args, "--back")
	}
	cmd := exec.Command(node.Program(), args...)
	cmd.Dir = n.Home
	cmd.Env = n.Env()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if e := cmd.Start(); e != nil {
		return "", e
	}
	go func() {
		if e := cmd.Wait(); e != nil {
			_ = node.WriteJSON(n.State("updates", key), updateResult{ID: key, Done: true, Error: "update worker stopped"})
		}
	}()
	return key, nil
}
func validUpdateID(s string) bool { _, e := hex.DecodeString(s); return len(s) == 32 && e == nil }
func updateWorker(c *cli.Ctx) error {
	id := c.Text("id")
	if !validUpdateID(id) {
		return errors.New("invalid update id")
	}
	var b strings.Builder
	c.Out = &b
	result := updateResult{ID: id, Done: true}
	if e := update(c); e != nil {
		result.Error = e.Error()
	}
	result.Text = strings.TrimSpace(b.String())
	if v, ok := probe(c, filepath.Join(c.Node.Home, ".local/bin/lynk"), "--version"); ok {
		result.Version = strings.TrimPrefix(v, "lynk ")
	}
	return node.WriteJSON(c.Node.State("updates", id), result)
}
func remoteUpdate(ctx context.Context, n *node.Node, name string, back bool) (string, error) {
	path := "/machine/update"
	if back {
		path += "?back"
	}
	var started updateResult
	if e := n.JSON(ctx, name, "POST", path, nil, &started); e != nil {
		return "", e
	}
	if !validUpdateID(started.ID) {
		return "", errors.New("could not start update")
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
		}
		var result updateResult
		if n.JSON(ctx, name, "GET", "/machine/update/"+started.ID, nil, &result) != nil || !result.Done || result.ID != started.ID {
			continue
		}
		if result.Error != "" {
			return "", errors.New(result.Error)
		}
		return result.Text, nil
	}
}

// afterSites lets a publish or another change of a site finish first, so that one of them does not leave the machines on
// different versions. A copy can take hours: then the update has to be started again.
func afterSites(c *cli.Ctx, n *node.Node) (func(), error) {
	end, err := SiteOperation(n, true)
	if err != errSites {
		return end, err
	}
	c.Note("A site is being changed. The update waits for that.")
	for limit := time.Now().Add(siteWait); time.Now().Before(limit); {
		select {
		case <-c.Done():
			return nil, c.Err()
		case <-time.After(sitePoll):
		}
		if end, err = SiteOperation(n, true); err != errSites {
			break
		}
	}
	return end, err
}

var sitePoll = 500 * time.Millisecond
var siteWait = 10 * time.Minute // remoteUpdate waits longer
var errSites = errors.New("a site operation or update is running. Try again when it finishes")

// Site operations and updates may be in separate processes. The kernel
// releases this machine-local guard on a crash.
func SiteOperation(n *node.Node, update bool) (func(), error) {
	path := n.State("site-operations.lock")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	mode := syscall.LOCK_SH
	if update {
		mode = syscall.LOCK_EX
	}
	if err = syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB); err != nil {
		f.Close()
		if err == syscall.EWOULDBLOCK {
			return nil, errSites
		}
		return nil, err
	}
	return func() { node.Unlock(f) }, nil
}
