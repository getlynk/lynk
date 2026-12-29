package project

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

// ErrNoSecret: there is none of that name, or it was removed.
var ErrNoSecret = errors.New("there is no secret of that name")
var errSecretConflict = errors.New("the secret changed. Check it before trying again")

const secretDir = "secrets/"

type secret struct {
	Name    string `json:"name"`
	Version uint64 `json:"version"`
	Value   []byte `json:"value,omitempty"`
	Removed bool   `json:"removed,omitempty"`
}

func goodSecret(name string) bool {
	kind, id, ok := strings.Cut(name, "/")
	return ok && settings.GoodName(kind) == nil && settings.GoodName(id) == nil
}

func openSecret(n *node.Node, name string, data []byte) (secret, error) {
	var v secret
	if !goodSecret(name) {
		return v, errVault
	}
	if len(data) == 0 {
		return secret{Name: name}, nil
	}
	if unseal(n, data, &v) != nil || v.Name != name || v.Version == 0 || v.Removed != (len(v.Value) == 0) {
		return secret{}, errVault
	}
	return v, nil
}

func (v secret) read() ([]byte, error) {
	if v.Version == 0 || v.Removed {
		return nil, ErrNoSecret
	}
	return v.Value, nil
}

// Secret reads a sealed record of the vault that belongs to LYNK and not to a project's .env files. Names are KIND/ID, such as
// hook/a1b2c3 and posthog/shop. It asks the hub for a newer one and uses the copy here if the hub is away.
func Secret(ctx context.Context, n *node.Node, name string) ([]byte, error) {
	v, _, e := fetchSecret(ctx, n, name)
	if e != nil {
		return nil, e
	}
	return v.read()
}

// LocalSecret reads the copy on this machine and asks nobody. The gateway uses it for each request.
func LocalSecret(n *node.Node, name string) ([]byte, error) {
	v, _, e := readSecret(n, n.Data("vault"), name)
	if e != nil {
		return nil, e
	}
	return v.read()
}

func readSecret(n *node.Node, dir, name string) (secret, snapshot, error) {
	s, e := localVault(dir, secretDir+name)
	if e != nil {
		return secret{}, snapshot{}, e
	}
	v, e := openSecret(n, name, s.Data)
	return v, s, e
}

// SaveSecret writes it on the hub and gives it to all machines that answer. The others get it within a minute.
func SaveSecret(ctx context.Context, n *node.Node, name string, value []byte) error {
	if len(value) == 0 || len(value) > 1<<20 {
		return errors.New("use a non-empty secret of at most 1 MB")
	}
	return changeSecret(ctx, n, name, value)
}

// DropSecret leaves an empty record: the backup refuses a vault that lost files.
func DropSecret(ctx context.Context, n *node.Node, name string) error {
	return changeSecret(ctx, n, name, nil)
}

func changeSecret(ctx context.Context, n *node.Node, name string, value []byte) error {
	v, rev, e := fetchSecret(ctx, n, name)
	if e != nil {
		return e
	}
	v.Version++
	v.Value, v.Removed = value, value == nil
	data, e := seal(n, v)
	if e != nil {
		return e
	}
	return publishVault(ctx, n, secretDir+name, snapshot{rev, data})
}

// A recovered hub may be behind this machine, even if it has no record at all.
func fetchSecret(ctx context.Context, n *node.Node, name string) (secret, string, error) {
	v, s, e := readSecret(n, n.Data("vault"), name)
	if e != nil || n.IsHub() {
		return v, s.Rev, e
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	var latest snapshot
	path := secretDir + name
	e = n.JSON(ctx, n.Settings().Network().Hub, "GET", "/vault/"+path+"?after="+s.Rev, nil, &latest)
	if errors.Is(e, node.ErrAway) || errors.Is(e, context.DeadlineExceeded) {
		return v, s.Rev, nil
	}
	if e != nil || latest.Rev == s.Rev {
		return v, s.Rev, e
	}
	if latest.Rev != "" && (len(latest.Data) == 0 || digest(latest.Data) != latest.Rev) {
		return secret{}, "", errVault
	}
	remote, e := openSecret(n, name, latest.Data)
	if e != nil {
		return secret{}, "", e
	}
	if v.Version > remote.Version {
		return v, s.Rev, publishVault(ctx, n, path, snapshot{latest.Rev, s.Data})
	}
	if e = storeVault(ctx, n, path, snapshot{s.Rev, latest.Data}, false); e != nil {
		return secret{}, "", e
	}
	// A push may have reached us while waiting for the answer.
	v, s, e = readSecret(n, n.Data("vault"), name)
	return v, s.Rev, e
}

// Called with the vault locked. A peer can skip versions if it slept through a change.
func storeSecret(ctx context.Context, n *node.Node, name string, old, next snapshot, hub bool) error {
	before, e := openSecret(n, name, old.Data)
	if e != nil {
		return e
	}
	after, e := openSecret(n, name, next.Data)
	if e != nil {
		return e
	}
	if hub && (old.Rev != next.Rev || after.Version <= before.Version) {
		return errSecretConflict
	}
	if after.Version < before.Version {
		return nil
	}
	if after.Version == before.Version && next.Rev != old.Rev {
		return errVault
	}
	return commitVault(ctx, n.Data("vault"), secretDir+name, next.Data, "Update secret "+name)
}

// List committed blob IDs so the minute poll need only fetch changed secrets.
func secretIndex(ctx context.Context, dir string) (map[string]string, error) {
	index := map[string]string{}
	meta := vaultGit(dir)
	if missing(filepath.Join(meta, "HEAD")) || missing(filepath.Join(meta, "refs", "heads", "main")) && missing(filepath.Join(meta, "packed-refs")) {
		return index, nil
	}
	out, e := git(ctx, dir, "ls-tree", "-r", "HEAD", "--", secretDir)
	if e != nil {
		return nil, errVault
	}
	for line := range strings.SplitSeq(out, "\n") {
		if line == "" {
			continue
		}
		// MODE TYPE ID, a tab and the path. Git before 2.36 can't print less.
		about, file, _ := strings.Cut(line, "\t")
		id := about[strings.LastIndexByte(about, ' ')+1:]
		name := strings.TrimSuffix(strings.TrimPrefix(file, secretDir), ".age")
		if !goodSecret(name) || file != secretDir+name+".age" {
			return nil, errVault
		}
		index[name] = id
	}
	return index, nil
}

func registerSecrets(d *node.Daemon) {
	d.Mux.HandleFunc("GET /vault-secrets", func(w http.ResponseWriter, r *http.Request) {
		if !d.IsHub() {
			http.Error(w, "the hub moved", 503)
			return
		}
		index, e := secretIndex(r.Context(), d.Data("vault"))
		if e != nil {
			http.Error(w, "vault unavailable", 500)
			return
		}
		node.Reply(w, index)
	})
	d.Every("secrets", time.Minute, func(ctx context.Context) error {
		if d.IsHub() {
			return nil
		}
		poll, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		var index map[string]string
		if e := d.JSON(poll, d.Settings().Network().Hub, "GET", "/vault-secrets", nil, &index); e != nil {
			return e
		}
		if index == nil {
			return errVault
		}
		local, e := secretIndex(ctx, d.Data("vault"))
		if e != nil {
			return e
		}
		for name, id := range local {
			if index[name] == id {
				delete(index, name)
			} else {
				index[name] = id
			}
		}
		var errs []error
		for name := range index {
			if _, _, e := fetchSecret(ctx, d.Node, name); e != nil {
				errs = append(errs, e)
			}
		}
		return errors.Join(errs...)
	})
}

// Check every sealed backup record even on a machine that has no local vault.
func secretVersions(ctx context.Context, n *node.Node, dir string) (map[string]uint64, error) {
	index, e := secretIndex(ctx, dir)
	if e != nil {
		return nil, e
	}
	versions := make(map[string]uint64, len(index))
	for name := range index {
		v, _, e := readSecret(n, dir, name)
		if e != nil {
			return nil, e
		}
		versions[name] = v.Version
	}
	return versions, nil
}
