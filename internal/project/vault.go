package project

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

type entry struct {
	Raw  []byte `json:"raw,omitempty"`
	Mode string `json:"mode,omitempty"` // shared, local, or kept on a named machine
}

type book struct {
	Joined    []string
	Conflicts map[string][]alternative
	Project   string
	Repo      string
	Version   uint64
	Items     map[string]entry
}

type snapshot struct {
	Rev  string
	Data []byte
}

var errVault = errors.New("cannot open the encrypted vault. Check the network age identity")
var errConflict = node.Fix("env_conflict", "the shared values changed. Check them before choosing which to keep", "lynk env list", false)

func seal(n *node.Node, v any) ([]byte, error) {
	b, e := json.Marshal(v)
	if e == nil {
		b, e = n.Seal(b)
	}
	if e != nil {
		return nil, errVault
	}
	return b, nil
}

func unseal(n *node.Node, b []byte, dst any) error {
	plain, e := n.Unseal(b)
	if e != nil || json.Unmarshal(plain, dst) != nil {
		return errVault
	}
	return nil
}

func openBook(n *node.Node, name string, b []byte) (book, error) {
	p, _ := Get(n.Settings(), name)
	repo := canonical(p.Repo)
	v := book{Project: name, Repo: repo, Items: map[string]entry{}}
	if len(b) == 0 {
		return v, nil
	}
	v = book{}
	if unseal(n, b, &v) != nil || v.Project != name || v.Items == nil {
		return book{}, errVault
	}
	if v.Repo != repo {
		return book{}, errors.New("these keys belong to a different repository. Check the project settings")
	}
	for k := range v.Conflicts {
		file, key, _ := strings.Cut(k, "\x00")
		if !validItem(file, key) {
			return book{}, errVault
		}
	}
	for k := range v.Items {
		file, key, _ := strings.Cut(k, "\x00")
		if !validItem(file, key) {
			return book{}, errVault
		}
	}
	return v, nil
}

// A restored bundle can have a working tree. Read only committed blobs there too.
func vaultGit(dir string) string {
	if !missing(filepath.Join(dir, ".git", "HEAD")) {
		return filepath.Join(dir, ".git")
	}
	return dir
}

func localVault(dir, name string) (snapshot, error) {
	if id, ok := strings.CutPrefix(name, secretDir); ok {
		if !goodSecret(id) {
			return snapshot{}, errors.New("use KIND/ID with two valid names for a secret")
		}
	} else if settings.GoodName(name) != nil {
		return snapshot{}, errVault
	}
	if missing(dir) {
		return snapshot{}, nil
	}
	meta := vaultGit(dir)
	if missing(filepath.Join(meta, "HEAD")) {
		if !missing(filepath.Join(dir, name+".age")) {
			return snapshot{}, errVault
		}
		return snapshot{}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if missing(filepath.Join(meta, "refs", "heads", "main")) && missing(filepath.Join(meta, "packed-refs")) {
		return snapshot{}, nil
	}
	file := name + ".age"
	raw, e := (&settings.Repo{Dir: dir}).At(ctx, "HEAD", file)
	if e != nil {
		if entry, err := git(ctx, dir, "ls-tree", "HEAD", "--", file); err == nil && entry == "" {
			return snapshot{}, nil
		}
		return snapshot{}, errVault
	}
	if raw == "" {
		return snapshot{}, errVault
	}
	b := []byte(raw)
	return snapshot{digest(b), b}, nil
}

// The hub compares and writes under one filesystem lock. A late peer response
// must never roll a machine's last good offline copy back.
func storeVault(ctx context.Context, n *node.Node, name string, s snapshot, hub bool) error {
	done, e := lock(ctx, n, "vault")
	if e != nil {
		return e
	}
	defer done()
	old, e := localVault(n.Data("vault"), name)
	if e != nil {
		return e
	}
	if !hub && bytes.Equal(s.Data, old.Data) {
		return nil
	}
	if id, ok := strings.CutPrefix(name, secretDir); ok {
		return storeSecret(ctx, n, id, old, s, hub)
	}
	if s.Rev != old.Rev {
		return errConflict
	}
	if bytes.Equal(s.Data, old.Data) {
		return nil
	}
	before, e := openBook(n, name, old.Data)
	if e != nil {
		return e
	}
	after, e := openBook(n, name, s.Data)
	if e != nil {
		return e
	}
	if hub && after.Version <= before.Version {
		return errConflict
	}
	return commitVault(ctx, n.Data("vault"), name, s.Data, "Update "+name)
}

// commitVault writes one vault file as a new commit, all or nothing.
func commitVault(ctx context.Context, dir, name string, data []byte, why string) error {
	file := name + ".age"
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	// A private index cannot strand the next writer. Only update-ref publishes.
	tmp, e := os.MkdirTemp("", "lynk-vault-*")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	run := func(in []byte, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.fsync=all", "-c", "user.name=LYNK", "-c", "user.email=lynk@localhost", "-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(gitEnv(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_INDEX_FILE="+filepath.Join(tmp, "index"))
		cmd.Stdin = bytes.NewReader(in)
		out, e := cmd.Output()
		if e != nil {
			return "", errVault
		}
		return strings.TrimSpace(string(out)), nil
	}
	meta := vaultGit(dir)
	if missing(filepath.Join(meta, "HEAD")) {
		if _, e = run(nil, "init", "--bare", "-b", "main"); e != nil {
			return e
		}
	}
	parent, e := run(nil, "rev-parse", "--verify", "HEAD")
	var parents []string
	if e == nil {
		if _, e = run(nil, "read-tree", parent); e != nil {
			return e
		}
		parents = []string{"-p", parent}
	} else if !missing(filepath.Join(meta, "refs", "heads", "main")) || !missing(filepath.Join(meta, "packed-refs")) {
		return errVault
	}
	blob, e := run(data, "hash-object", "-w", "--stdin")
	if e != nil {
		return e
	}
	if _, e = run(nil, "update-index", "--add", "--cacheinfo", "100644", blob, file); e != nil {
		return e
	}
	tree, e := run(nil, "write-tree")
	if e != nil {
		return e
	}
	commit, e := run(nil, append([]string{"commit-tree", tree, "-m", why}, parents...)...)
	if e != nil {
		return e
	}
	ctx = context.WithoutCancel(ctx)
	_, e = run(nil, "update-ref", "HEAD", commit, parent)
	return e
}

func registerVault(d *node.Daemon) {
	registerSecrets(d)
	d.Mux.HandleFunc("PUT /vault-copy/{name...}", func(w http.ResponseWriter, r *http.Request) {
		if d.IsHub() || r.Header.Get("X-Lynk-From") != d.Settings().Network().Hub {
			http.Error(w, "only the hub sends copies", 409)
			return
		}
		var s snapshot
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 24<<20)).Decode(&s) != nil ||
			len(s.Data) == 0 || storeVault(r.Context(), d.Node, r.PathValue("name"), s, false) != nil {
			http.Error(w, "cannot save the copy", 409)
			return
		}
		node.Reply(w, true)
	})
	d.Mux.HandleFunc("GET /vault/{name...}", func(w http.ResponseWriter, r *http.Request) {
		if !d.IsHub() {
			http.Error(w, "the hub moved", 503)
			return
		}
		done, e := lock(r.Context(), d.Node, "vault")
		if e != nil {
			return
		}
		defer done()
		s, e := localVault(d.Data("vault"), r.PathValue("name"))
		if e != nil {
			http.Error(w, "vault unavailable", 500)
			return
		}
		if s.Rev == r.URL.Query().Get("after") {
			s.Data = nil
			node.Reply(w, s)
			return
		}
		if strings.HasPrefix(r.PathValue("name"), secretDir) {
			node.Reply(w, s)
			return
		}
		reply, e := describe(r.Context(), d.Data("vault"), r.PathValue("name"), s)
		if e != nil {
			http.Error(w, "vault unavailable", 500)
			return
		}
		node.Reply(w, reply)
	})
	d.Mux.HandleFunc("PUT /vault/{name...}", func(w http.ResponseWriter, r *http.Request) {
		if !d.IsHub() {
			http.Error(w, "the hub moved", 503)
			return
		}
		end, e := d.BeginWrite()
		if e != nil {
			node.Reject(w, e, 503)
			return
		}
		defer end()
		var s snapshot
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 24<<20)).Decode(&s) != nil || len(s.Data) == 0 {
			http.Error(w, "bad vault change", 400)
			return
		}
		if e = storeVault(r.Context(), d.Node, r.PathValue("name"), s, true); e != nil {
			if errors.Is(e, errConflict) || errors.Is(e, errSecretConflict) {
				node.Reject(w, e, 409)
			} else {
				http.Error(w, "could not save the encrypted vault record", 500)
			}
			return
		}
		// Deliver now to reachable machines. The minute poll catches up after sleep.
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		var group sync.WaitGroup
		for _, m := range d.Settings().Names("machines") {
			if m != d.Name {
				group.Go(func() { _ = d.JSON(ctx, m, "PUT", "/vault-copy/"+r.PathValue("name"), s, nil) })
			}
		}
		group.Wait()
		node.Reply(w, true)
	})
	d.Every("env", time.Minute, func(ctx context.Context) error {
		out := Env{}
		var errs []error
		for _, name := range d.Settings().Names("projects") {
			v, _, _, e := fetchBook(ctx, d.Node, name)
			if e != nil {
				errs = append(errs, e)
				continue
			}
			p, e := Get(d.Settings(), name)
			if e != nil || !p.enabled(d.Name) {
				continue
			}
			if repo, e := git(ctx, p.dir(d.Node), "remote", "get-url", "origin"); e != nil || canonical(repo) != canonical(p.Repo) {
				continue
			}
			for _, root := range trees(ctx, p.dir(d.Node)) {
				if p.liveMain(ctx, d.Node, root) {
					continue
				}
				if _, e = os.Stat(root); e != nil {
					continue
				}
				s, e := deliver(ctx, d.Node, p, root, v, "", nil, false, false)
				if root == p.dir(d.Node) {
					out[name] = s
				}
				if e != nil {
					errs = append(errs, fmt.Errorf("%s: %w", name, e))
				}
			}
		}
		return errors.Join(d.Tell("env", out), errors.Join(errs...))
	})
}

func fetchBook(ctx context.Context, n *node.Node, name string) (book, string, bool, error) {
	s, e := localVault(n.Data("vault"), name)
	if e != nil {
		return book{}, "", false, e
	}
	offline := false
	if !n.IsHub() {
		var latest reply
		ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		e = n.JSON(ctx, n.Settings().Network().Hub, "GET", "/vault/"+name+"?after="+s.Rev, nil, &latest)
		if e != nil {
			offline = true
		} else if s.Rev != latest.Rev {
			if latest.Rev != "" && (len(latest.Data) == 0 || latest.Rev != digest(latest.Data)) {
				return book{}, "", false, errVault
			}
			next, e := reconcile(ctx, n, name, s, latest)
			if e != nil {
				return book{}, "", false, e
			}
			if next.Rev != latest.Rev {
				if e = n.JSON(ctx, n.Settings().Network().Hub, "PUT", "/vault/"+name, snapshot{latest.Rev, next.Data}, nil); e != nil {
					return book{}, "", false, e
				}
			}
			if e = storeVault(ctx, n, name, snapshot{s.Rev, next.Data}, false); e != nil {
				return book{}, "", false, e
			}
			s = next
		}
	}
	v, e := openBook(n, name, s.Data)
	return v, s.Rev, offline, e
}

func publishBook(ctx context.Context, n *node.Node, v book, rev string) error {
	v.Version++
	b, e := seal(n, v)
	if e != nil {
		return e
	}
	return publishVault(ctx, n, v.Project, snapshot{rev, b})
}

func publishVault(ctx context.Context, n *node.Node, name string, s snapshot) error {
	if e := n.JSON(ctx, n.Settings().Network().Hub, "PUT", "/vault/"+name, s, nil); e != nil {
		return e
	}
	if !n.IsHub() {
		return storeVault(ctx, n, name, s, false)
	}
	return nil
}
