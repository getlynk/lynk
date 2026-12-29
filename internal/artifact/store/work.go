package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"time"
)

// Work is one task, as commands and the page show it.
type Work struct {
	Key      string    `json:"key"`
	Project  string    `json:"project"`
	Base     string    `json:"base"` // the commit it starts from
	Machine  string    `json:"machine"`
	Model    string    `json:"model,omitempty"` // PROVIDER/MODEL
	Isolated bool      `json:"isolated"`
	Then     string    `json:"then,omitempty"` // a hook that hears of the end
	By       string    `json:"by"`
	Made     time.Time `json:"made"`
	Attempt  int       `json:"attempt"`
	Status   string    `json:"status"` // starting, running, waiting, completed, failed, stopped, unconfirmed or unknown
	Thread   string    `json:"thread,omitempty"`
	Link     string    `json:"link,omitempty"`
	Dir      string    `json:"dir,omitempty"`    // its folder on the machine
	Commit   string    `json:"commit,omitempty"` // what it left, if the folder is clean and past the base
	Ended    time.Time `json:"ended,omitzero"`
	Problem  string    `json:"problem,omitempty"` // why it did not start, or why nobody knows
}

// WorkAttempt is also the receipt kept on the starting machine. No prompt travels with it.
type WorkAttempt struct {
	Work
	ID         string
	Ref        string // the requested base, before resolving it
	From       string
	Root       string // key that owns the isolated repository, empty for the project checkout
	SourceRoot string // where a fresh isolated repository takes its base
	Since      string // where the work of --from began, so that the change can be seen
	Title      string
	HookID     string
	Sent       bool
}

var (
	workKey        = regexp.MustCompile(`^[a-zA-Z0-9._/-]{1,128}$`)
	ErrWorkLimit   = errors.New("the network has reached its work limit for the last 24 hours. Try later")
	ErrWorkChanged = errors.New("the work changed. Check it again with lynk work show")
)

func ValidWorkKey(key string) bool { return workKey.MatchString(key) }

func readWork(row *sql.Row) (a WorkAttempt, err error) {
	var b string
	if err = row.Scan(&b); errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	if err != nil {
		return a, err
	}
	err = json.Unmarshal([]byte(b), &a)
	return
}

const latestWork = "SELECT record FROM work WHERE key=? AND latest"

func (s *Store) Work(ctx context.Context, key string) (WorkAttempt, error) {
	return readWork(s.DB().QueryRowContext(ctx, latestWork, key))
}

// ReserveWork returns the winner of a concurrent add. A retry names the exact attempt it replaces.
// A receipt (ID already set) restores a start that was missing from a backup. It spends no new allowance.
func (s *Store) ReserveWork(ctx context.Context, a WorkAttempt, previous string, limit int) (WorkAttempt, bool, error) {
	if !ValidWorkKey(a.Key) {
		return WorkAttempt{}, false, Bad("invalid work key")
	}
	created := false
	err := s.change(ctx, func(tx *sql.Tx) error {
		old, err := readWork(tx.QueryRow(latestWork, a.Key))
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if err == nil && previous == "" {
			a = old
			return nil
		}
		if previous != old.ID {
			return ErrWorkChanged
		}
		if a.ID == "" || previous != "" {
			if limit == 0 {
				limit = 20
			}
			now := time.Now().UTC()
			var used int
			if err := tx.QueryRow("SELECT count(*) FROM work WHERE started>?", now.Add(-24*time.Hour).UnixMilli()).Scan(&used); err != nil {
				return err
			}
			if used >= limit {
				return ErrWorkLimit
			}
			if err := tx.QueryRow("SELECT coalesce(max(attempt),0)+1 FROM work WHERE key=?", a.Key).Scan(&a.Attempt); err != nil {
				return err
			}
			a.ID, a.Made, a.Status = NewID(), now, "starting"
			a.Thread, a.Dir, a.Link, a.Commit, a.Problem, a.Ended, a.Sent = "", "", "", "", "", time.Time{}, false
			created = true
		}
		if previous != "" {
			if _, err := tx.Exec("UPDATE work SET latest=0 WHERE id=?", previous); err != nil {
				return err
			}
		}
		return saveWork(tx, a)
	})
	return a, created && err == nil, err
}

// AdoptWork takes over a later attempt that only the machine knew, from before the hub came back from a backup.
func (s *Store) AdoptWork(ctx context.Context, a WorkAttempt) error {
	return s.change(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE work SET latest=0 WHERE key=?", a.Key); err != nil {
			return err
		}
		return saveWork(tx, a)
	})
}

// saveWork adds the latest attempt. A receipt can have the number of another one: of a key that was removed and used
// again after the backup, or while its machine was gone. The machine knows better.
func saveWork(tx *sql.Tx, a WorkAttempt) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT OR REPLACE INTO work(id,key,attempt,started,latest,ended,pending,record) VALUES(?,?,?,?,1,?,?,?)", a.ID, a.Key, a.Attempt, a.Made.UnixMilli(), workEnd(a), a.Then != "" && !a.Sent, string(b))
	return err
}

func workEnd(a WorkAttempt) any {
	if a.Ended.IsZero() {
		return nil
	}
	return a.Ended.UnixMilli()
}

// Only the named attempt may change. An old reply cannot overwrite a retry or revive removed work.
func (s *Store) UpdateWork(ctx context.Context, a WorkAttempt) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return s.change(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE work SET record=?,ended=?,pending=? WHERE id=? AND key=? AND attempt=? AND record IS NOT NULL", string(b), workEnd(a), a.Then != "" && !a.Sent, a.ID, a.Key, a.Attempt)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrWorkChanged
		}
		return nil
	})
}

func (s *Store) workRows(ctx context.Context, where string, args ...any) ([]WorkAttempt, error) {
	rows, err := s.DB().QueryContext(ctx, "SELECT record FROM work WHERE "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkAttempt
	for rows.Next() {
		var raw string
		var a WorkAttempt
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) ListWork(ctx context.Context, limit int) ([]WorkAttempt, error) {
	return s.workRows(ctx, "latest ORDER BY started DESC,rowid DESC LIMIT ?", limit)
}

func (s *Store) WorkHistory(ctx context.Context, key string) ([]WorkAttempt, error) {
	return s.workRows(ctx, "key=? AND record IS NOT NULL ORDER BY attempt DESC", key)
}

func (s *Store) DueWork(ctx context.Context, at time.Time) ([]WorkAttempt, error) {
	return s.workRows(ctx, `record IS NOT NULL AND (pending OR ended IS NULL OR (latest AND ended<=?)) ORDER BY started`, at.Add(-90*24*time.Hour).UnixMilli())
}

func (s *Store) RemoveWork(ctx context.Context, key, id string) error {
	return s.change(ctx, func(tx *sql.Tx) error {
		a, err := readWork(tx.QueryRow(latestWork, key))
		if err != nil {
			return err
		}
		if a.ID != id {
			return ErrWorkChanged
		}
		if _, err := tx.Exec("UPDATE work SET latest=0,record=NULL,pending=0 WHERE key=?", key); err != nil {
			return err
		}
		// A forgotten start still counts for the limit of a day.
		_, err = tx.Exec("DELETE FROM work WHERE record IS NULL AND started<=?", time.Now().Add(-7*24*time.Hour).UnixMilli())
		return err
	})
}
