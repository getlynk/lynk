package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Who identifies the writer for history and reading progress. Access is checked by the daemon or page.
type Who struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Space  string `json:"-"`
	Job    string `json:"-"`
	person string
}

func (s *Store) Writer(ctx context.Context, name string, machine bool) (Who, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 300 {
		return Who{}, Bad("missing or invalid writer")
	}
	w := Who{Name: name, Kind: "person"}
	if machine {
		w.Kind = "agent"
	}
	err := s.change(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRow("SELECT id FROM spaces ORDER BY created_at LIMIT 1").Scan(&w.Space)
		if errors.Is(err, sql.ErrNoRows) {
			w.Space = NewID()
			_, err = tx.Exec("INSERT INTO spaces VALUES (?, 'home', ?)", w.Space, now())
		}
		if err != nil {
			return err
		}
		err = tx.QueryRow("SELECT id FROM principals WHERE kind=? AND (login=? OR (login IS NULL AND name=?)) ORDER BY created_at LIMIT 1", w.Kind, strings.ToLower(name), name).Scan(&w.ID)
		if errors.Is(err, sql.ErrNoRows) {
			w.ID = NewID()
			_, err = tx.Exec("INSERT INTO principals(id,kind,name,created_at) VALUES(?,?,?,?)", w.ID, w.Kind, name, now())
		}
		return err
	})
	w.person = w.ID
	return w, err
}
