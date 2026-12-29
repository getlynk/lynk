package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Snapshot writes a consistent copy of the database to a temporary file, which the caller removes.
// Every object it mentions is already on disk, so copying the database first and the objects after it is a full backup.
func (s *Store) Snapshot(ctx context.Context) (string, error) {
	f := filepath.Join(s.dir, "tmp", "snapshot-"+NewID())
	_, err := s.DB().ExecContext(ctx, "VACUUM INTO ?", f)
	if err != nil {
		os.Remove(f)
	}
	return f, err
}

// sameSchema refuses a database that has anything in it that this program didn't make, such as a trigger.
func sameSchema(db *sql.DB) error {
	fresh, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer fresh.Close()
	fresh.SetMaxOpenConns(1) // each connection would get a memory of its own
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version < 4 || version > len(migrations) {
		return Bad("unsupported artifact backup version")
	}
	if err := migrateTo(fresh, version); err != nil {
		return err
	}
	const all = "SELECT coalesce(group_concat(type || name || coalesce(sql, ''), char(0)), '') FROM (SELECT * FROM sqlite_master WHERE name NOT IN ('sqlite_stat1','sqlite_stat2','sqlite_stat3','sqlite_stat4') ORDER BY type, name)"
	var want, got string
	if err := errors.Join(fresh.QueryRow(all).Scan(&want), db.QueryRow(all).Scan(&got)); err != nil {
		return err
	}
	if got != want {
		return Bad("this database was not made by this program, or was changed")
	}
	return nil
}

// Check looks for damage: the database itself, the log of changes, and every object. With `content` it reads and
// hashes every byte.
func (s *Store) Check(ctx context.Context, content bool) ([]string, error) {
	out, err := check(ctx, s.DB(), s.objectPath, content)
	if err != nil {
		return nil, err
	}
	strays, err := s.strays(ctx)
	if strays > 0 {
		out = append(out, fmt.Sprintf("%d files on disk belong to nothing", strays))
	}
	return out, err
}

// strays counts files that no table knows, such as something that should have been deleted for good.
func (s *Store) strays(ctx context.Context) (n int, err error) {
	err = filepath.WalkDir(filepath.Join(s.dir, "objects"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if st, err := d.Info(); err != nil || time.Since(st.ModTime()) < time.Hour { // may be on its way in
			return nil
		}
		parts := strings.Split(filepath.ToSlash(path), "/")
		var known bool
		if err := s.DB().QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM objects WHERE space_id = ? AND digest = ?)", parts[len(parts)-4], parts[len(parts)-3]+":"+parts[len(parts)-1]).Scan(&known); err != nil {
			return err
		}
		if !known {
			n++
		}
		return nil
	})
	return n, err
}

// count runs a query that finds what should not be there.
func count(ctx context.Context, db *sql.DB, query string) (n int, err error) {
	err = db.QueryRowContext(ctx, "SELECT count(*) FROM ("+query+")").Scan(&n)
	return n, err
}

func check(ctx context.Context, db *sql.DB, path func(space, digest string) string, content bool) ([]string, error) {
	var out []string
	var ok string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&ok); err != nil {
		return nil, err
	} else if ok != "ok" {
		out = append(out, "database: "+ok)
	}
	for text, query := range map[string]string{
		"rows point at something that is not there": "SELECT 1 FROM pragma_foreign_key_check",
		"versions lost files":                       "SELECT 1 FROM versions v WHERE purged_at IS NULL AND NOT EXISTS (SELECT 1 FROM version_files f WHERE f.item_id = v.item_id AND f.number = v.number)",
		"artifacts don't have their latest version": "SELECT 1 FROM items i WHERE latest != (SELECT max(number) FROM versions v WHERE v.item_id = i.id)",
		"versions are not in the log":               "SELECT 1 FROM versions v WHERE NOT EXISTS (SELECT 1 FROM events e WHERE e.space_id = (SELECT space_id FROM items i WHERE i.id = v.item_id) AND e.item_id = v.item_id AND e.version = v.number AND e.action IN ('create', 'update'))",
		"details of the log are missing":            "SELECT 1 FROM events e WHERE detail_hash != '' AND NOT EXISTS (SELECT 1 FROM event_details d WHERE d.space_id = e.space_id AND d.seq = e.seq) AND NOT EXISTS (SELECT 1 FROM versions v WHERE v.item_id = e.item_id AND v.purged_at IS NOT NULL)",
	} {
		if n, err := count(ctx, db, query); err != nil {
			return nil, err
		} else if n > 0 {
			out = append(out, fmt.Sprintf("%d %s", n, text))
		}
	}
	for _, one := range []func(context.Context, *sql.DB) ([]string, error){checkLog, checkVersions} {
		found, err := one(ctx, db)
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}

	// First the whole list, because a query that stays open for hours keeps the database from tidying up.
	type object struct {
		space, digest string
		size          int64
	}
	var objects []object
	rows, err := db.QueryContext(ctx, "SELECT space_id, digest, size FROM objects")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var o object
		if err := rows.Scan(&o.space, &o.digest, &o.size); err != nil {
			return nil, err
		}
		objects = append(objects, o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, o := range objects {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := checkObject(path(o.space, o.digest), o.digest, o.size, content); err != nil {
			var still bool // or was it purged since we made the list?
			if e := db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM objects WHERE space_id = ? AND digest = ?)", o.space, o.digest).Scan(&still); e != nil {
				return nil, e
			}
			if still {
				out = append(out, fmt.Sprintf("%s: %v", o.digest, err))
			}
		}
	}
	return out, nil
}

// checkLog follows the chain of hashes through every entry.
func checkLog(ctx context.Context, db *sql.DB) (out []string, err error) {
	rows, err := db.QueryContext(ctx, `SELECT e.space_id, e.seq, e.at, e.actor_id, e.for_id, e.action, e.item_id, e.version, e.detail_hash, e.hash, coalesce(d.salt || d.detail, '')
		FROM events e LEFT JOIN event_details d ON d.space_id = e.space_id AND d.seq = e.seq ORDER BY e.space_id, e.seq`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	prev, last, in := "", int64(0), ""
	for rows.Next() {
		var seq int64
		var version int
		var space, at, actor, person, action, item, detailHash, hash, detail string
		if err := rows.Scan(&space, &seq, &at, &actor, &person, &action, &item, &version, &detailHash, &hash, &detail); err != nil {
			return nil, err
		}
		if space != in {
			prev, last, in = "", 0, space
		}
		if seq != last+1 || hash != chain(prev, space, seq, at, actor, person, action, item, version, detailHash) || detail != "" && hashOf(detail) != detailHash {
			out = append(out, fmt.Sprintf("log: entry %d does not add up", seq))
		}
		prev, last = hash, seq
	}
	return out, rows.Err()
}

// checkVersions compares each version's digest with its list of files.
func checkVersions(ctx context.Context, db *sql.DB) (out []string, err error) {
	rows, err := db.QueryContext(ctx, `SELECT v.item_id, v.number, v.digest, f.path, f.digest FROM versions v JOIN version_files f ON f.item_id = v.item_id AND f.number = v.number
		ORDER BY v.item_id, v.number, f.path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var now, want string
	var files []File
	done := func() {
		if now != "" && Digest(files) != want {
			out = append(out, now+" is not what was published")
		}
		files = files[:0]
	}
	for rows.Next() {
		var item, digest string
		var number int
		var f File
		if err := rows.Scan(&item, &number, &digest, &f.Path, &f.Digest); err != nil {
			return nil, err
		}
		if name := fmt.Sprintf("%s version %d", item, number); name != now {
			done()
			now, want = name, digest
		}
		files = append(files, f)
	}
	done()
	return out, rows.Err()
}

func checkObject(file, digest string, size int64, content bool) error {
	f, err := os.Open(file)
	if err != nil {
		return errors.New("missing")
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || st.Size() != size {
		return errors.New("wrong size")
	}
	if !content {
		return nil
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if "sha256:"+hex.EncodeToString(h.Sum(nil)) != digest {
		return errors.New("damaged")
	}
	return nil
}

// InspectCopy checks the schema before trusting any names in a snapshot.
// fetch installs each object at its canonical path before the full check.
func InspectCopy(ctx context.Context, dir string, fetch func(space, digest, path string) error) error {
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: filepath.Join(dir, "artifacts.db")}).EscapedPath()+"?immutable=1&mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	if err := sameSchema(db); err != nil {
		return err
	}
	s := Store{dir: dir}
	rows, err := db.QueryContext(ctx, "SELECT space_id,digest FROM objects")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var space, digest string
		if err := rows.Scan(&space, &digest); err != nil {
			return err
		}
		if !isID(space) || !isDigest(digest) {
			return Bad("invalid object name in backup")
		}
		if fetch != nil {
			if err := fetch(space, digest, s.objectPath(space, digest)); err != nil {
				return err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	problems, err := check(ctx, db, s.objectPath, true)
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return fmt.Errorf("damaged artifact backup: %s", problems[0])
	}
	return nil
}

// Restored leaves a gap before the next version so a lost version link
// cannot silently point to the first change after recovery.
func Restored(ctx context.Context, dir, name string) error {
	s, err := Open(dir)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.MarkRecovered(ctx, name)
}

func (s *Store) MarkRecovered(ctx context.Context, name string) error {
	who, err := s.Writer(ctx, name, true)
	if err != nil {
		return err
	}
	return s.change(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO settings VALUES ('restored_at', ?) ON CONFLICT DO UPDATE SET value=excluded.value", now()); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT OR REPLACE INTO settings SELECT 'recovered/'||id, latest FROM items"); err != nil {
			return err
		}
		return record(tx, who, "recover", "", 0, nil)
	})
}
