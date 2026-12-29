package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"
)

// Event is one line of the log.
type Event struct {
	Seq     int64           `json:"seq"`
	At      string          `json:"at"`
	By      string          `json:"by"`
	For     string          `json:"for,omitempty"`
	Action  string          `json:"action"`
	Item    string          `json:"item,omitempty"`
	Version int             `json:"version,omitempty"`
	Detail  json.RawMessage `json:"detail,omitempty"`
	Hash    string          `json:"hash"`
}

func chain(prev, space string, seq int64, at, actor, person, action, item string, version int, detail string) string {
	line, _ := json.Marshal([]any{prev, space, seq, at, actor, person, action, item, version, detail})
	return hashOf(string(line))
}

func record(tx *sql.Tx, who Who, action, item string, version int, detail map[string]any) error {
	var seq int64
	var prev string
	err := tx.QueryRow("SELECT seq, hash FROM events WHERE space_id = ? ORDER BY seq DESC LIMIT 1", who.Space).Scan(&seq, &prev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	seq++
	if who.Job != "" {
		detail = maps.Clone(detail)
		if detail == nil {
			detail = map[string]any{}
		}
		detail["job"] = who.Job
	}
	hash := ""
	if detail != nil {
		text, err := json.Marshal(detail)
		if err != nil {
			return err
		}
		salt := NewID() + NewID()
		hash = hashOf(salt + string(text))
		if _, err := tx.Exec("INSERT INTO event_details VALUES (?, ?, ?, ?)", who.Space, seq, salt, string(text)); err != nil {
			return err
		}
	}
	at := now()
	_, err = tx.Exec("INSERT INTO events VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)", who.Space, seq, at, who.ID, who.person, action, item, version, hash,
		chain(prev, who.Space, seq, at, who.ID, who.person, action, item, version, hash))
	return err
}

// Record writes down something that changed nothing, such as opening a page or being refused. The same thing again
// within an hour is not written again.
func (s *Store) Record(ctx context.Context, who Who, action, item string, version int, detail map[string]any) error {
	text := ""
	if detail != nil {
		b, err := json.Marshal(detail)
		if err != nil {
			return err
		}
		text = string(b)
	}
	if action != "backup" {
		key := fmt.Sprintln(who.Space, who.ID, action, item, version)
		s.recent.Lock()
		if len(s.accessed) > 10000 {
			clear(s.accessed)
		}
		known := time.Since(s.accessed[key]) < time.Hour
		if !known {
			s.accessed[key] = time.Now()
		}
		s.recent.Unlock()
		if known {
			return nil
		}
	}
	return s.change(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO accesses (space_id, at, actor_id, for_id, action, item_id, version, detail) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
			who.Space, now(), who.ID, who.person, action, item, version, text)
		return err
	})
}

// forget drops what is only kept for a while.
func (s *Store) forget(ctx context.Context) error {
	if err := s.dropAbandoned(ctx); err != nil {
		return err
	}
	return s.change(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("DELETE FROM accesses WHERE at < ?", before(90*24*time.Hour))
		_, err2 := tx.Exec("DELETE FROM requests WHERE made_at < ?", before(7*24*time.Hour))
		return errors.Join(err, err2)
	})
}

// Access is something that changed nothing.
type Access struct {
	At      string          `json:"at"`
	By      string          `json:"by"`
	For     string          `json:"for,omitempty"`
	Action  string          `json:"action"`
	Item    string          `json:"item,omitempty"`
	Version int             `json:"version,omitempty"`
	Detail  json.RawMessage `json:"detail,omitempty"`
}

// Accesses are the newest ones first.
func (s *Store) Accesses(ctx context.Context, space, item string, limit int) ([]Access, error) {
	rows, err := s.DB().QueryContext(ctx, `SELECT a.at, coalesce(p.name, a.actor_id), CASE WHEN a.for_id = a.actor_id THEN '' ELSE coalesce(b.name, a.for_id) END, a.action, a.item_id, a.version, a.detail
		FROM accesses a LEFT JOIN principals p ON p.id = a.actor_id LEFT JOIN principals b ON b.id = a.for_id
		WHERE a.space_id = ? AND (? = '' OR a.item_id = ?) ORDER BY a.id DESC LIMIT ?`, space, item, item, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Access{}
	for rows.Next() {
		var a Access
		var detail string
		if err := rows.Scan(&a.At, &a.By, &a.For, &a.Action, &a.Item, &a.Version, &detail); err != nil {
			return nil, err
		}
		if detail != "" {
			a.Detail = json.RawMessage(detail)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Events after seq, oldest first. The last seq is the place to continue from.
func (s *Store) Events(ctx context.Context, who Who, item string, after int64, limit int) ([]Event, error) {
	rows, err := s.DB().QueryContext(ctx, `SELECT e.seq, e.at, coalesce(p.name, e.actor_id), CASE WHEN e.for_id = e.actor_id THEN '' ELSE coalesce(b.name, e.for_id) END,
		e.action, e.item_id, e.version, coalesce(d.detail, ''), e.hash
		FROM events e LEFT JOIN principals p ON p.id = e.actor_id LEFT JOIN principals b ON b.id = e.for_id
		LEFT JOIN event_details d ON d.space_id = e.space_id AND d.seq = e.seq
		WHERE e.space_id = ? AND e.seq > ? AND (? = '' OR e.item_id = ?)
		ORDER BY e.seq LIMIT ?`, who.Space, after, item, item, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var detail string
		if err := rows.Scan(&e.Seq, &e.At, &e.By, &e.For, &e.Action, &e.Item, &e.Version, &detail, &e.Hash); err != nil {
			return nil, err
		}
		if detail != "" {
			e.Detail = json.RawMessage(detail)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
