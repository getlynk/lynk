package artifact

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"syscall"
)

const stamp = "2006-01-02T150405.000000000Z"

var savedName = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d{6}\.\d{9}Z$`)
var repos = []string{"settings", "vault"}
var parts = []string{"artifacts", "settings", "vault"}

type snapshot struct {
	At       string            `json:"at"`
	Digests  map[string]string `json:"digests"`
	Purged   int               `json:"purged"`
	Accepted int               `json:"accepted"`
}

func latest(n *node.Node) string {
	entries, _ := os.ReadDir(n.Data("backups"))
	for _, entry := range slices.Backward(entries) {
		if entry.IsDir() && savedName.MatchString(entry.Name()) {
			return entry.Name()
		}
	}
	return ""
}
func saved(dir string) (snapshot, error) {
	var s snapshot
	b, e := os.ReadFile(filepath.Join(dir, "copy.json"))
	if e == nil {
		e = json.Unmarshal(b, &s)
	}
	return s, e
}
func git(ctx context.Context, dir string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "core.hooksPath=/dev/null", "-c", "transfer.fsckObjects=true"}, args...)...)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s failed in %s: %w", args[0], filepath.Base(dir), err)
	}
	return nil
}

// The peer serves a live snapshot, or a specific immutable generation of a backup.
func serveCopies(d *node.Daemon, s *store.Store) {
	d.Mux.HandleFunc("GET /copies/latest", func(w http.ResponseWriter, r *http.Request) { node.Reply(w, latest(d.Node)) })
	d.Mux.HandleFunc("GET /copies/{rev}/{part}", func(w http.ResponseWriter, r *http.Request) {
		rev, part := r.PathValue("rev"), r.PathValue("part")
		path := ""
		if rev == "live" && s != nil {
			switch part {
			case "artifacts":
				file, e := s.Snapshot(r.Context())
				if e != nil {
					http.Error(w, "snapshot failed", 500)
					return
				}
				defer os.Remove(file)
				path = file
			case "settings", "vault":
				_, e := os.Stat(d.Data(part))
				if part == "vault" && (errors.Is(e, os.ErrNotExist) || git(r.Context(), d.Data(part), "rev-parse", "--verify", "--quiet", "HEAD") != nil) {
					w.WriteHeader(204)
					return
				}
				dir, e := os.MkdirTemp(d.Data(), "bundle-")
				if e != nil {
					http.Error(w, "no room for backup", 500)
					return
				}
				defer os.RemoveAll(dir)
				path = filepath.Join(dir, "repo.bundle")
				if git(r.Context(), d.Data(part), "bundle", "create", path, "--all", "HEAD") != nil {
					http.Error(w, "could not copy "+part, 500)
					return
				}
			}
		} else if savedName.MatchString(rev) && slices.Contains(parts, part) {
			dir := d.Data("backups", rev)
			snap, e := saved(dir)
			if e != nil {
				http.NotFound(w, r)
				return
			}
			if part == "vault" && snap.Digests[part] == "" {
				w.WriteHeader(204)
				return
			}
			path = copyFile(dir, part)
			w.Header().Set("X-Lynk-Digest", snap.Digests[part])
		}
		if path == "" {
			http.NotFound(w, r)
			return
		}
		if rev == "live" {
			sum, e := digest(path, false)
			if e != nil {
				http.Error(w, "cannot read snapshot", 500)
				return
			}
			w.Header().Set("X-Lynk-Digest", sum)
		}
		http.ServeFile(w, r, path)
	})
	d.Mux.HandleFunc("GET /copies/{rev}/objects/{space}/{hash}", func(w http.ResponseWriter, r *http.Request) {
		rev, space, hash := r.PathValue("rev"), r.PathValue("space"), r.PathValue("hash")
		if store.IDOrNone(space) == "" || !objectHash.MatchString(hash) {
			http.NotFound(w, r)
			return
		}
		if rev == "live" && s != nil {
			f, e := s.Object(space, "sha256:"+hash)
			if e != nil {
				http.NotFound(w, r)
				return
			}
			defer f.Close()
			http.ServeContent(w, r, "", time.Time{}, f)
			return
		}
		if !savedName.MatchString(rev) {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, d.Data("backups", rev, "artifacts", "objects", space, "sha256", hash[:2], hash))
	})
}

var objectHash = regexp.MustCompile(`^[a-f0-9]{64}$`)

func copyFile(dir, part string) string {
	if part == "artifacts" {
		return filepath.Join(dir, part, "artifacts.db")
	}
	return filepath.Join(dir, part+".bundle")
}
func (x client) receive(from, route, to, want string) (string, error) {
	r, err := x.Peer(x.Context, from, "GET", route, nil, nil)
	if err != nil {
		return "", err
	}
	defer r.Body.Close()
	if r.StatusCode == 204 && strings.HasSuffix(route, "/vault") {
		return "", nil
	}
	if want == "" {
		want = r.Header.Get("X-Lynk-Digest")
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(x.Data(), &fs); err != nil {
		return "", err
	}
	if r.ContentLength < 0 || fs.Bavail*uint64(fs.Bsize) < uint64(r.ContentLength)+(64<<20) {
		return "", errors.New("not enough space to keep a checked copy")
	}
	if err := os.MkdirAll(filepath.Dir(to), 0700); err != nil {
		return "", err
	}
	f, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), r.Body)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return "", err
	}
	if fmt.Sprintf("sha256:%x", h.Sum(nil)) != want {
		return "", errors.New("a file arrived damaged")
	}
	return want, nil
}
func unpackRepos(ctx context.Context, dir string, snap snapshot) error {
	for _, part := range repos {
		if part == "vault" && snap.Digests[part] == "" {
			continue
		}
		file := copyFile(dir, part)
		if err := git(ctx, dir, "clone", "--quiet", "--bare", file, part); err != nil {
			return err
		}
		target := filepath.Join(dir, part)
		if err := git(ctx, target, "fsck", "--strict", "--full"); err != nil {
			return err
		}
		if err := git(ctx, target, "remote", "remove", "origin"); err != nil {
			return err
		}
	}
	r := settings.Repo{Dir: filepath.Join(dir, "settings")}
	f, e := r.Load(ctx)
	if e != nil {
		return e
	}
	return f.Valid(nil)
}
func (x client) pull(from, rev, dir, previous string) (snapshot, error) {
	snap := snapshot{At: time.Now().UTC().Format(stamp), Digests: map[string]string{}}
	prefix := "/copies/" + rev + "/"
	for _, part := range parts {
		sum, e := x.receive(from, prefix+part, copyFile(dir, part), "")
		if e != nil {
			return snap, e
		}
		snap.Digests[part] = sum
	}
	if err := unpackRepos(x.Context, dir, snap); err != nil {
		return snap, err
	}
	err := store.InspectCopy(x.Context, filepath.Join(dir, "artifacts"), func(space, sum, path string) error {
		hash := strings.TrimPrefix(sum, "sha256:")
		if previous != "" {
			rel, _ := filepath.Rel(dir, path)
			old := filepath.Join(previous, rel)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return err
			}
			if os.Link(old, path) == nil {
				if got, e := digest(path, false); e == nil && got == sum {
					return nil
				}
				if e := os.Remove(path); e != nil {
					return e
				}
			}
		}
		_, e := x.receive(from, prefix+"objects/"+space+"/"+hash, path, sum)
		return e
	})
	if err != nil {
		return snap, err
	}
	return snap, nil
}
func readDB(dir string) (*sql.DB, error) {
	return sql.Open("sqlite", "file:"+(&url.URL{Path: copyFile(dir, "artifacts")}).EscapedPath()+"?mode=ro&immutable=1")
}
func compare(ctx context.Context, dir, previous string, snap *snapshot, accept bool) error {
	db, err := readDB(dir)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var count, unexpected int
	if err := db.QueryRowContext(ctx, "SELECT count(*),count(purged_at),count(*) FILTER(WHERE purged_at IS NOT NULL AND NOT from_trash) FROM versions").Scan(&count, &snap.Purged, &unexpected); err != nil {
		return err
	}
	snap.Accepted = unexpected
	if previous == "" {
		return nil
	}
	old, err := saved(previous)
	if err != nil {
		return err
	}
	for _, part := range repos {
		if old.Digests[part] == "" {
			continue
		}
		cmd := exec.CommandContext(ctx, "git", "bundle", "list-heads", copyFile(previous, part), "HEAD")
		out, e := cmd.Output()
		fields := strings.Fields(string(out))
		if e != nil || len(fields) != 2 || fields[1] != "HEAD" || git(ctx, filepath.Join(dir, part), "merge-base", "--is-ancestor", fields[0], "HEAD") != nil {
			return fmt.Errorf("%s history no longer contains the last backup", part)
		}
		if part == "vault" {
			names, e := exec.CommandContext(ctx, "git", "-C", filepath.Join(dir, part), "diff", "--name-only", "--diff-filter=D", fields[0], "HEAD", "--", "*.age").Output()
			if e != nil || len(names) > 0 {
				return errors.New("project files disappeared from the vault")
			}
		}
	}
	if old.Digests["vault"] != "" && snap.Digests["vault"] == "" {
		return errors.New("vault is missing")
	}
	if _, err = db.ExecContext(ctx, "ATTACH DATABASE ? AS old", "file:"+(&url.URL{Path: copyFile(previous, "artifacts")}).EscapedPath()+"?immutable=1&mode=ro"); err != nil {
		return err
	}
	var lost bool
	err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM old.events e LEFT JOIN main.events n USING(space_id,seq) WHERE n.hash IS NULL OR n.hash!=e.hash)
 OR EXISTS(SELECT 1 FROM old.versions v LEFT JOIN main.versions n USING(item_id,number) WHERE n.item_id IS NULL OR (n.purged_at IS NULL AND v.digest!=n.digest))`).Scan(&lost)
	if err != nil {
		return err
	}
	if lost || unexpected-old.Accepted >= min(20, max(2, count/10)) {
		if !accept {
			return errors.New("history changed or many versions were deleted. Keeping the last good backup. Review the change before using --accept")
		}
	} else {
		snap.Accepted = old.Accepted
	}
	return nil
}
func thin(dir string, now time.Time) error {
	list, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	lastDay := ""
	next := -1
	for _, entry := range slices.Backward(list) {
		if !entry.IsDir() || !savedName.MatchString(entry.Name()) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		s, e := saved(path)
		if e != nil {
			return e
		}
		at, e := time.Parse(stamp, entry.Name())
		if e != nil {
			return e
		}
		age := now.Sub(at)
		day := entry.Name()[:10]
		keep := next < 0 || age < 24*time.Hour || age < 30*24*time.Hour && (lastDay != day || next > s.Purged)
		lastDay, next = day, s.Purged
		if !keep {
			gone := filepath.Join(dir, ".deleting-"+entry.Name())
			if err := os.Rename(path, gone); err != nil {
				return err
			}
			if err := os.RemoveAll(gone); err != nil {
				return err
			}
		}
	}
	return nil
}
