// Package store keeps artifacts: their bytes as files named by hash, and everything else in one SQLite database.
//
// Rules that hold everywhere:
//   - A version never changes. An update adds a version.
//   - Bytes are on disk and synced before the database mentions them.
//   - Every change is written together with its entry in the log of events.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound = errors.New("not found")
	ErrInUse    = errors.New("another program is using this folder")
	ErrFull     = errors.New("there is no room left here, so nothing new is accepted")
)

// Bad is a mistake of the caller, in words meant for them.
type Bad string

func (e Bad) Error() string { return string(e) }

// Conflict: someone else published a version since the caller looked.
type Conflict struct{ Latest int }

func (e Conflict) Details() map[string]any { return map[string]any{"latest": e.Latest} }

func (e Conflict) Error() string {
	return fmt.Sprintf("version %d is the latest one now; look at it before you publish over it", e.Latest)
}

// Missing lists objects that must be uploaded first.
type Missing []string

func (e Missing) Error() string { return fmt.Sprintf("%d objects are not uploaded yet", len(e)) }

type Store struct {
	checkpoint sync.Mutex
	dir        string
	MinFree    uint64     // bytes that must stay free on the disk
	MaxTotal   int64      // bytes that all objects together may take; 0 for no limit
	capacity   sync.Mutex // one space check at a time, through the end of a new object's insertion
	write      sync.Mutex // one writer at a time, which SQLite wants anyway

	mu sync.RWMutex // guards db while a restore replaces it
	db *sql.DB

	index   *index
	reading sync.Mutex                                                  // held while the words of a file are read
	Words   func(space string, f File, most int) (text string, ok bool) // set at the start: for kinds this package can't read

	lock *os.File // held while this program uses the folder

	recent   sync.Mutex
	accessed map[string]time.Time // what Record wrote down in the last hour
}

func Open(dir string) (*Store, error) {
	for _, d := range []string{dir, filepath.Join(dir, "objects"), filepath.Join(dir, "tmp")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	// Two programs in one folder would clean up behind each other's back.
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	// The one before may still be ending, or a command it just started may hold the file for a moment.
	for end := time.Now().Add(time.Second); syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			lock.Close()
			return nil, ErrInUse
		}
	}
	// Whatever was being written when the server stopped was never finished.
	left, _ := filepath.Glob(filepath.Join(dir, "tmp", "*"))
	for _, f := range left {
		os.Remove(f)
	}
	db, err := open(filepath.Join(dir, "artifacts.db"))
	if err != nil {
		lock.Close()
		return nil, err
	}
	s := &Store{dir: dir, db: db, lock: lock, accessed: map[string]time.Time{}, MinFree: 5 << 30}
	if s.index, err = openIndex(filepath.Join(dir, "search.db")); err != nil {
		db.Close()
		lock.Close()
		return nil, err
	}
	return s, s.finishRemovals()
}

// Rehearse opens a copy of a database that another program is using, to see whether this one could take over.
func Rehearse(dir string) error {
	live, err := sql.Open("sqlite", "file:"+(&url.URL{Path: filepath.Join(dir, "artifacts.db")}).EscapedPath()+"?mode=ro&_pragma=busy_timeout(10000)")
	if err != nil {
		return err
	}
	defer live.Close()
	t, err := os.MkdirTemp("", "lynk-rehearsal-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(t)
	if _, err := live.Exec("VACUUM INTO ?", filepath.Join(t, "copy.db")); err != nil {
		return err
	}
	db, err := open(filepath.Join(t, "copy.db"))
	if err != nil {
		return err
	}
	return db.Close()
}

func open(file string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: file}).EscapedPath()+"?_txlock=immediate&_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=secure_delete(1)")
	if err != nil {
		return nil, err
	}
	if err := errors.Join(safeVersion(db), migrate(db)); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// safeVersion refuses an SQLite that can damage a database in WAL mode: https://sqlite.org/wal.html#walresetbug
func safeVersion(db *sql.DB) error {
	var v string
	if err := db.QueryRow("SELECT sqlite_version()").Scan(&v); err != nil {
		return err
	}
	var major, minor, patch int
	fmt.Sscanf(v, "%d.%d.%d", &major, &minor, &patch)
	if major*1000000+minor*1000+patch < 3051003 {
		return fmt.Errorf("built with SQLite %s, which can lose data; 3.51.3 or newer is needed", v)
	}
	return nil
}

func migrate(db *sql.DB) error { return migrateTo(db, len(migrations)) }

func migrateTo(db *sql.DB, version int) error {
	var have int
	if err := db.QueryRow("PRAGMA user_version").Scan(&have); err != nil {
		return err
	}
	if have < 0 || have > version {
		return fmt.Errorf("the database has version %d and this program only knows %d: run a newer program", have, len(migrations))
	}
	for i := have; i < version; i++ {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i] + fmt.Sprintf("; PRAGMA user_version = %d", i+1)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Close() error {
	return errors.Join(s.index.db.Close(), s.DB().Close(), s.lock.Close())
}

func (s *Store) DB() *sql.DB {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.db
}

// change runs one write. Either all of it happens, with its events, or nothing.
func (s *Store) change(ctx context.Context, f func(*sql.Tx) error) error {
	return s.changeThen(ctx, f, nil)
}

// changeThen also runs `after` once the write is safe, before anyone else can write.
func (s *Store) changeThen(ctx context.Context, f func(*sql.Tx) error, after func() error) error {
	s.write.Lock()
	defer s.write.Unlock()
	tx, err := s.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil || after == nil {
		return err
	}
	return after()
}

const timeFormat = "2006-01-02T15:04:05.000Z"

func now() string { return time.Now().UTC().Format(timeFormat) }

func before(d time.Duration) string { return time.Now().Add(-d).UTC().Format(timeFormat) }

// NewID is 80 random bits in letters that can't be mistaken for each other.
func NewID() string {
	const letters = "0123456789abcdefghjkmnpqrstvwxyz"
	b := make([]byte, 16)
	rand.Read(b)
	for i := range b {
		b[i] = letters[b[i]&31]
	}
	return string(b)
}

func hashOf(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func (s *Store) setting(key string) (string, error) {
	var v string
	err := s.DB().QueryRow("SELECT value FROM settings WHERE key = ?", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// PublicURL is the address in links. It has no trailing slash.
func (s *Store) PublicURL() string { v, _ := s.setting("public_url"); return v }

func (s *Store) SetPublicURL(ctx context.Context, who Who, address string) error {
	return s.change(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO settings VALUES ('public_url', ?) ON CONFLICT DO UPDATE SET value = excluded.value", strings.TrimRight(address, "/")); err != nil {
			return err
		}
		return record(tx, who, "settings.address", "", 0, nil)
	})
}

func free(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// Status is what a health check needs.
type Status struct {
	Artifacts  int      `json:"artifacts"`
	Versions   int      `json:"versions"`
	Bytes      int64    `json:"bytes"` // each object counted once
	Free       uint64   `json:"disk_free"`
	LastBackup string   `json:"last_backup_at,omitempty"`
	LastCheck  string   `json:"last_check_at,omitempty"`
	Waiting    int      `json:"asks_waiting"` // for more than ten minutes, with no agent that took them
	Problems   []string `json:"problems"`     // found by the last check
}

func (s *Store) Status(ctx context.Context, space string) (Status, error) {
	left, err := free(s.dir)
	if err != nil {
		return Status{}, err
	}
	st := Status{Free: left, Problems: []string{}}
	err = s.DB().QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM items WHERE space_id = ?1 AND trashed_at IS NULL),
		(SELECT count(*) FROM versions v JOIN items i ON i.id = v.item_id WHERE i.space_id = ?1),
		(SELECT coalesce(sum(size), 0) FROM objects WHERE space_id = ?1),
		coalesce((SELECT max(at) FROM accesses WHERE space_id = ?1 AND action = 'backup'), ''),
		coalesce((SELECT value FROM settings WHERE key = 'last_check_at'), ''),
		(SELECT count(*) FROM asks WHERE space_id = ?1 AND state = 'open' AND changed_at < ?2)`, space, before(10*time.Minute)).
		Scan(&st.Artifacts, &st.Versions, &st.Bytes, &st.LastBackup, &st.LastCheck, &st.Waiting)
	if err != nil {
		return st, err
	}
	if v, err := s.setting("problems"); err != nil || v == "" {
		return st, err
	} else {
		return st, json.Unmarshal([]byte(v), &st.Problems)
	}
}

// Care reads everything back once a week, and drops uploads that were never published. Status shows the result.
func (s *Store) Care(ctx context.Context) error {
	last, err := s.setting("last_check_at")
	found, err2 := s.setting("problems")
	every := 7 * 24 * time.Hour
	if found != "" && found != "[]" {
		every = 24 * time.Hour // look again soon, so that what was repaired disappears
	}
	if err := errors.Join(err, err2); err != nil || last > before(every) {
		return err
	}
	if err := s.forget(ctx); err != nil {
		return err
	}
	problems, err := s.Check(ctx, true)
	if err != nil {
		return err
	}
	list, _ := json.Marshal(append([]string{}, problems...))
	return s.change(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO settings VALUES ('last_check_at', ?), ('problems', ?) ON CONFLICT DO UPDATE SET value = excluded.value", now(), string(list))
		return err
	})
}
