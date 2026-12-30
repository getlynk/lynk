package hook

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	_ "modernc.org/sqlite"
)

const (
	maxWaiting = 1000
	maxBytes   = 200 << 20
	minFree    = 1 << 30
	keepRuns   = 30
)

func randomID() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

type queue struct {
	*sql.DB
	dir      string
	mu       sync.Mutex
	draining map[string]time.Time // a stopped hook that finishes its queue, because it moves
}

func (q *queue) drain(hook string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.draining[hook] = time.Now().Add(5 * time.Second) // the command asks again and again
}

func (q *queue) drains(hook string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return time.Now().Before(q.draining[hook])
}

const dropped = "not run, the hook was removed"

// drop ends what still waits. A claim without a runner waits too: it would be tried again.
func (q *queue) drop(hook string) error {
	which := " AND tries=0"
	if lock, err := lockFile(q.lockPath(hook)); err == nil {
		defer node.Unlock(lock)
		which = ""
	} else if !errors.Is(err, syscall.EWOULDBLOCK) {
		return err
	}
	now := time.Now().UnixNano()
	if _, err := q.Exec("UPDATE runs SET tries=max(tries,1),started=CASE started WHEN 0 THEN ? ELSE started END,ended=?,exit=1,why=? WHERE hook=? AND ended=0"+which, now, now, dropped, hook); err != nil {
		return err
	}
	// Nobody can ask for what arrived any more, so it goes. The list of runs and their output stay.
	_, err := q.Exec("UPDATE runs SET body=NULL,header='{}' WHERE hook=? AND ended<>0", hook)
	return err
}

func openQueue(n *node.Node) (*queue, error) {
	dir := n.Data("hooks")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := (&url.URL{Path: filepath.Join(dir, "hooks.db")}).EscapedPath()
	db, err := sql.Open("sqlite", "file:"+path+"?_txlock=immediate&_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=secure_delete(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
 CREATE TABLE IF NOT EXISTS seen (
 hook TEXT NOT NULL, delivery TEXT NOT NULL, expires INTEGER NOT NULL,
 PRIMARY KEY(hook,delivery)) WITHOUT ROWID;
 CREATE INDEX IF NOT EXISTS expiry ON seen(expires);
 CREATE TABLE IF NOT EXISTS runs (
 seq INTEGER PRIMARY KEY, hook TEXT NOT NULL, id TEXT UNIQUE NOT NULL,
 delivery TEXT NOT NULL, via TEXT NOT NULL, arrived INTEGER NOT NULL,
 header BLOB NOT NULL, body BLOB, again TEXT NOT NULL,
 tries INTEGER NOT NULL DEFAULT 0, started INTEGER NOT NULL DEFAULT 0,
 ended INTEGER NOT NULL DEFAULT 0, exit INTEGER NOT NULL DEFAULT 0,
 why TEXT NOT NULL DEFAULT '', logsize INTEGER NOT NULL DEFAULT 0);
 CREATE INDEX IF NOT EXISTS history ON runs(hook,seq);
 CREATE TABLE IF NOT EXISTS notices(hook TEXT PRIMARY KEY, sent INTEGER NOT NULL);
 `)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &queue{DB: db, dir: dir, draining: map[string]time.Time{}}, nil
}

func (q *queue) log(id string) string        { return filepath.Join(q.dir, id+".log") }
func (q *queue) lockPath(hook string) string { return filepath.Join(q.dir, hook+".lock") }

var errStopped = node.Fix("hook_paused", "could not save a result. Check the disk before you start the hook again", "lynk hook list", false)

// A nonempty lock file stops both admission and execution. Extending the
// existing inode needs no new file or data block, even on a full disk.
func (q *queue) stopped(hook string) error {
	info, err := os.Stat(q.lockPath(hook))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Size() != 0 {
		return errStopped
	}
	return nil
}

// The caller checks its own settings inside this same immediate transaction.
// A move taking the receipts must see every delivery admitted before the pause.
func (q *queue) enqueue(tx *sql.Tx, h settings.Hook, d Delivery) error {
	if h.Paused || h.ID != d.Hook {
		return ErrLater
	}
	if err := q.stopped(h.ID); err != nil {
		return err
	}
	now := time.Now()
	if _, err := tx.Exec("DELETE FROM seen WHERE expires<=?", now.Unix()); err != nil {
		return err
	}
	result, err := tx.Exec("INSERT OR IGNORE INTO seen VALUES(?,?,?)", h.ID, d.ID, now.Add(7*24*time.Hour).Unix())
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if h.Queue == "latest" {
		if _, err = tx.Exec("DELETE FROM runs WHERE hook=? AND tries=0", h.ID); err != nil {
			return err
		}
	}
	header, err := json.Marshal(d.Header)
	if err != nil {
		return err
	}
	var count, size int64
	if err = tx.QueryRow("SELECT count(*) FROM runs WHERE hook=? AND tries=0", h.ID).Scan(&count); err != nil {
		return err
	}
	// Finished logs have their size in the row. The one still being
	// written must be counted from disk.
	var running string
	if err = tx.QueryRow("SELECT id FROM runs WHERE hook=? AND tries>0 AND ended=0", h.ID).Scan(&running); err == nil {
		if info, statErr := os.Stat(q.log(running)); statErr == nil {
			size = info.Size()
		} else if !os.IsNotExist(statErr) {
			return statErr
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var disk syscall.Statfs_t
	if err = syscall.Statfs(q.dir, &disk); err != nil {
		return err
	}
	if count >= maxWaiting || uint64(disk.Bavail)*uint64(disk.Bsize) < minFree {
		return ErrLater
	}
	old, size, err := trim(tx, h.ID, size+int64(len(d.Body)+len(header)+len(d.ID)+len(d.Again)), 0)
	if err != nil {
		return err
	}
	if size > maxBytes {
		return ErrLater
	}
	if d.At.IsZero() {
		d.At = now
	}
	_, err = tx.Exec(`INSERT INTO runs(hook,id,delivery,via,arrived,header,body,again)
 VALUES(?,?,?,?,?,?,?,?)`, h.ID, randomID(), d.ID, d.Via, d.At.UnixNano(), header, d.Body, d.Again)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err == nil {
		q.forget(old)
	}
	return err
}

// trim takes the oldest finished runs out until the hook has room for size bytes more, but leaves the newest ones alone.
// It says which ones went, for forget, and how much the hook holds with those bytes.
func trim(tx *sql.Tx, hook string, size int64, leave int) (old []string, total int64, err error) {
	rows, err := tx.Query(`SELECT id,ended,coalesce(length(body),0)+length(header)+length(delivery)+length(again)+logsize
 FROM runs WHERE hook=? ORDER BY (ended=0) DESC,seq DESC`, hook)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	total = size
	kept := 0
	for rows.Next() {
		var id string
		var end, bytes int64
		if err = rows.Scan(&id, &end, &bytes); err != nil {
			return nil, 0, err
		}
		if end != 0 {
			if kept >= leave && (kept >= keepRuns || len(old) > 0 || total+bytes > maxBytes) {
				old = append(old, id)
				continue
			}
			kept++
		}
		total += bytes
	}
	if err = rows.Err(); err != nil {
		return nil, 0, err
	}
	rows.Close()
	for _, id := range old {
		if _, err = tx.Exec("DELETE FROM runs WHERE id=?", id); err != nil {
			return nil, 0, err
		}
	}
	return old, total, nil
}

// forget removes the output of runs that are gone from the database.
func (q *queue) forget(old []string) {
	for _, id := range old {
		_ = os.Remove(q.log(id))
	}
}

const runColumns = "id,delivery,via,arrived,started,ended,exit,why,tries"

func scanRun(row interface{ Scan(...any) error }) (Run, error) {
	var r Run
	var arrived, start, end int64
	err := row.Scan(&r.ID, &r.Delivery, &r.Via, &arrived, &start, &end, &r.Exit, &r.Why, &r.Try)
	r.Arrived = time.Unix(0, arrived)
	if start != 0 {
		r.Start = time.Unix(0, start)
	}
	if end != 0 {
		r.End = time.Unix(0, end)
		r.Duration = max(0, r.End.Sub(r.Start))
	}
	return r, err
}

type reader interface{ QueryRow(string, ...any) *sql.Row }

func payload(db reader, hook string, r Run) (Delivery, error) {
	d := Delivery{Hook: hook, ID: r.Delivery, Via: r.Via, At: r.Arrived}
	var header []byte
	if err := db.QueryRow("SELECT header,body,again FROM runs WHERE hook=? AND id=?", hook, r.ID).Scan(&header, &d.Body, &d.Again); err != nil {
		return Delivery{}, err
	}
	return d, json.Unmarshal(header, &d.Header)
}

// Only the owner of the file lock can see a previous claim here. A claim
// survives latest, and counts as an attempt even if the shell never started.
func (q *queue) claim(hook string) (Run, Delivery, error) {
	tx, err := q.Begin()
	if err != nil {
		return Run{}, Delivery{}, err
	}
	defer tx.Rollback()
	if err = q.stopped(hook); err != nil {
		return Run{}, Delivery{}, err
	}
	r, err := scanRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE hook=? AND ended=0 ORDER BY tries DESC,seq LIMIT 1", hook))
	if err != nil || r.Try >= 2 {
		return r, Delivery{}, err
	}
	d, err := payload(tx, hook, r)
	if err != nil {
		return Run{}, Delivery{}, err
	}
	if r.Try == 1 {
		// Remove the partial log before a follower can see the second attempt.
		if err := os.Remove(q.log(r.ID)); err != nil && !os.IsNotExist(err) {
			return Run{}, Delivery{}, err
		}
	}
	r.Try++
	r.Start = time.Now()
	if _, err = tx.Exec("UPDATE runs SET tries=?,started=? WHERE id=?", r.Try, r.Start.UnixNano(), r.ID); err != nil {
		return Run{}, Delivery{}, err
	}
	return r, d, tx.Commit()
}

// Reserve a notice with the result so even a restart cannot send a second
// failure in the same hour.
func (q *queue) finish(h settings.Hook, r Run) (bool, error) {
	tx, err := q.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var size int64
	if info, err := os.Stat(q.log(r.ID)); err == nil {
		size = info.Size()
	} else if !os.IsNotExist(err) {
		return false, err
	}
	res, err := tx.Exec("UPDATE runs SET ended=?,exit=?,why=?,logsize=? WHERE hook=? AND id=? AND ended=0", r.End.UnixNano(), r.Exit, r.Why, size, h.ID, r.ID)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return false, errors.New("the claim is missing")
	}
	var tell bool
	if r.Exit != 0 && h.OnFail != "nothing" {
		res, err = tx.Exec(`INSERT INTO notices VALUES(?,?) ON CONFLICT(hook) DO UPDATE SET sent=excluded.sent WHERE sent<=?`, h.ID, r.End.Unix(), r.End.Add(-time.Hour).Unix())
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return false, err
		}
		tell = n == 1
	}
	// Logs can grow after admission. The result just saved stays even if it is over the limit alone.
	old, _, err := trim(tx, h.ID, 0, 1)
	if err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	q.forget(old)
	return tell, nil
}

func (q *queue) state(hook string) (s State, err error) {
	s.Hook = hook
	if err = q.QueryRow("SELECT count(*) FROM runs WHERE hook=? AND tries=0", hook).Scan(&s.Waiting); err != nil {
		return
	}
	rows, err := q.Query("SELECT "+runColumns+" FROM runs WHERE hook=? AND tries>0 ORDER BY seq DESC", hook)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return s, err
		}
		if r.End.IsZero() {
			s.Running = &r
		} else {
			s.Last = append(s.Last, r)
		}
	}
	if err = rows.Err(); err != nil {
		return
	}
	return s, q.stopped(hook)
}

type receipts struct {
	Seen    map[string]int64
	Sent    int64
	Dropped int // deliveries that a removal left without a run
}

// export runs after the local pause. The same transaction that excludes
// admission checks for a drained queue and reads the surviving receipts.
func (q *queue) export(hook string) (*receipts, error) {
	tx, err := q.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var pending bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM runs WHERE hook=? AND ended=0)", hook).Scan(&pending); err != nil || pending {
		return nil, err
	}
	r := &receipts{Seen: map[string]int64{}}
	if err = tx.QueryRow("SELECT coalesce(max(sent),0) FROM notices WHERE hook=?", hook).Scan(&r.Sent); err != nil {
		return nil, err
	}
	if err = tx.QueryRow("SELECT count(*) FROM runs WHERE hook=? AND why=?", hook, dropped).Scan(&r.Dropped); err != nil {
		return nil, err
	}
	rows, err := tx.Query("SELECT delivery,expires FROM seen WHERE hook=? AND expires>?", hook, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var expires int64
		if err = rows.Scan(&id, &expires); err != nil {
			return nil, err
		}
		r.Seen[id] = expires
	}
	return r, rows.Err()
}

func (q *queue) importSeen(hook string, r receipts) error {
	tx, err := q.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for id, expires := range r.Seen {
		if _, err = tx.Exec(`INSERT INTO seen VALUES(?,?,?) ON CONFLICT(hook,delivery) DO UPDATE SET expires=max(expires,excluded.expires)`, hook, id, expires); err != nil {
			return err
		}
	}
	if _, err = tx.Exec("INSERT INTO notices VALUES(?,?) ON CONFLICT(hook) DO UPDATE SET sent=max(sent,excluded.sent)", hook, r.Sent); err != nil {
		return err
	}
	return tx.Commit()
}
