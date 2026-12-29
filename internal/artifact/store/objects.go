package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var isDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString
var isID = regexp.MustCompile(`^[0-9a-hjkmnp-tv-z]{16}$`).MatchString

// IDOrNone is for noting what someone asked for: only a real id is worth keeping.
func IDOrNone(s string) string {
	if isID(s) {
		return s
	}
	return ""
}

// objectPath is the only place that knows where bytes are: objects/SPACE/sha256/ab/abcd...
func (s *Store) objectPath(space, digest string) string {
	name, hash, _ := strings.Cut(digest, ":")
	return filepath.Join(s.dir, "objects", space, name, hash[:2], hash)
}

// Lacking returns which of these objects the space doesn't have yet.
func (s *Store) Lacking(ctx context.Context, space string, digests []string) ([]string, error) {
	out := []string{}
	for _, h := range digests {
		if !isDigest(h) {
			return nil, Bad("not a digest, like sha256:...: " + h)
		}
		var one int
		err := s.DB().QueryRowContext(ctx, "SELECT 1 FROM objects WHERE space_id = ? AND digest = ?", space, h).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			out = append(out, h)
		} else if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Put stores bytes that must have this digest. Putting the same bytes twice is fine.
func (s *Store) Put(ctx context.Context, space, digest string, r io.Reader) error {
	if !isDigest(digest) {
		return Bad("not a digest, like sha256:...: " + digest)
	}
	if free(s.dir) < s.MinFree {
		return ErrFull
	}
	var used int64
	if err := s.DB().QueryRowContext(ctx, "SELECT coalesce(sum(size), 0) FROM objects").Scan(&used); err != nil {
		return err
	} else if s.MaxTotal > 0 && used > s.MaxTotal {
		return ErrFull
	}
	size, err := s.putFile(space, digest, r)
	if err != nil {
		return err
	}
	return s.change(ctx, func(tx *sql.Tx) error {
		// A purge may have taken the file away between the rename and here.
		if _, err := os.Stat(s.objectPath(space, digest)); err != nil {
			return fmt.Errorf("object went away while it was stored: %w", err)
		}
		_, err := tx.Exec("INSERT INTO objects VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING", space, digest, size, now())
		return err
	})
}

func (s *Store) putFile(space, digest string, r io.Reader) (int64, error) {
	tmp, err := os.CreateTemp(filepath.Join(s.dir, "tmp"), "put-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(tmp, h), &guarded{r: r, s: s})
	if err != nil {
		return 0, err
	}
	if got := "sha256:" + hex.EncodeToString(h.Sum(nil)); got != digest {
		return 0, Bad("the bytes that arrived are not the ones announced: " + got)
	}
	if err := errors.Join(tmp.Chmod(0o400), tmp.Sync(), tmp.Close()); err != nil {
		return 0, err
	}
	to := s.objectPath(space, digest)
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return 0, err
	}
	if err := os.Rename(tmp.Name(), to); err != nil {
		return 0, err
	}
	// The name has to survive a power cut too, and so do the folders it is in.
	for d := filepath.Dir(to); ; d = filepath.Dir(d) {
		if err := syncDir(d); err != nil {
			return 0, err
		}
		if d == filepath.Clean(s.dir) {
			return size, nil
		}
	}
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// guarded stops a single large upload from filling the disk.
type guarded struct {
	r    io.Reader
	s    *Store
	read int64
}

func (g *guarded) Read(p []byte) (int, error) {
	n, err := g.r.Read(p)
	if before := g.read; before>>23 != (g.read+int64(n))>>23 && free(g.s.dir) < g.s.MinFree { // every 8 MB
		return n, ErrFull
	}
	g.read += int64(n)
	return n, err
}

// Object opens stored bytes. The caller has checked that the asker may see something that holds them.
func (s *Store) Object(space, digest string) (*os.File, error) {
	if !isDigest(digest) {
		return nil, ErrNotFound
	}
	f, err := os.Open(s.objectPath(space, digest))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	return f, err
}

// dropUnused takes objects that no version mentions out of the database, and notes their files for removal. Bytes leave
// only in two cases: a purge, and uploads that never became part of a version, after a week.
func dropUnused(tx *sql.Tx, space string, digests []string) error {
	for _, d := range digests {
		r, err := tx.Exec(`DELETE FROM objects WHERE space_id = ? AND digest = ?
			AND NOT EXISTS (SELECT 1 FROM version_files f WHERE f.space_id = objects.space_id AND f.digest = objects.digest)`, space, d)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			continue
		}
		if _, err := tx.Exec("INSERT INTO removals VALUES (?, ?) ON CONFLICT DO NOTHING", space, d); err != nil {
			return err
		}
	}
	return nil
}

// dropAbandoned lets go of uploads that were never published, after a week.
func (s *Store) dropAbandoned(ctx context.Context) error {
	return s.changeThen(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO removals SELECT space_id, digest FROM objects o WHERE created_at < ?
			AND NOT EXISTS (SELECT 1 FROM version_files f WHERE f.space_id = o.space_id AND f.digest = o.digest) ON CONFLICT DO NOTHING`, before(7*24*time.Hour)); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM objects WHERE EXISTS (SELECT 1 FROM removals r WHERE r.space_id = objects.space_id AND r.digest = objects.digest)
			AND NOT EXISTS (SELECT 1 FROM version_files f WHERE f.space_id = objects.space_id AND f.digest = objects.digest)`)
		return err
	}, s.finishRemovals)
}

// finishRemovals deletes the files that a purge noted. Runs while nobody else can write: after a purge, and at start.
func (s *Store) finishRemovals() error {
	rows, err := s.DB().Query(`SELECT r.space_id, r.digest, EXISTS (SELECT 1 FROM objects o WHERE o.space_id = r.space_id AND o.digest = r.digest) FROM removals r`)
	if err != nil {
		return err
	}
	type removal struct {
		space, digest string
		back          bool // the same bytes were uploaded again meanwhile
	}
	var todo []removal
	for rows.Next() {
		var r removal
		if err := rows.Scan(&r.space, &r.digest, &r.back); err != nil {
			rows.Close()
			return err
		}
		todo = append(todo, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range todo {
		if !r.back {
			// What was made out of it, see the package made
			_, hash, _ := strings.Cut(r.digest, ":")
			found, _ := filepath.Glob(filepath.Join(s.dir, "made", "*", r.space, hash[:2], hash+"-*"))
			for _, f := range found {
				if err := os.RemoveAll(f); err != nil {
					return err
				}
			}
			// Gone from the disk before it is gone from the list, also if the power fails in between.
			file := s.objectPath(r.space, r.digest)
			if err := os.Remove(file); err == nil {
				err = syncDir(filepath.Dir(file))
				if err != nil {
					return err
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if _, err := s.DB().Exec("DELETE FROM removals WHERE space_id = ? AND digest = ?", r.space, r.digest); err != nil {
			return err
		}
	}
	return nil
}
