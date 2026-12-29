package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Look is what a person has seen of an artifact.
type Look struct {
	Version int
	At      string
}

// Look notes that a person has seen a version, and returns what they had seen before. Agents don't look.
func (s *Store) Look(ctx context.Context, who Who, item string, version int) (before Look, err error) {
	if who.Kind != "person" {
		return Look{}, nil
	}
	return before, s.change(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRow("SELECT version, at FROM looks WHERE person_id = ? AND item_id = ?", who.ID, item).Scan(&before.Version, &before.At)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = tx.Exec("INSERT INTO looks VALUES (?, ?, ?, ?) ON CONFLICT DO UPDATE SET version = max(version, excluded.version), at = excluded.at", who.ID, item, version, now())
		return err
	})
}

// LookedAt is what the caller has seen of one artifact.
func (s *Store) LookedAt(ctx context.Context, who Who, item string) (l Look, err error) {
	err = s.DB().QueryRowContext(ctx, "SELECT version, at FROM looks WHERE person_id = ? AND item_id = ?", who.ID, item).Scan(&l.Version, &l.At)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return l, err
}

// New is something that a person has not seen yet: a new artifact, a new version, or an answer.
type New struct {
	Item
	Seen int    // the newest version they know, 0 if none
	Note string // of the newest version
	Ask  *Ask   // what they had asked for, if this answers it
}

// News is what is new for a person, newest first. What they never opened stops being new after two weeks.
func (s *Store) News(ctx context.Context, who Who) ([]New, error) {
	if who.Kind != "person" {
		return nil, nil
	}
	seen := map[string]Look{}
	rows, err := s.DB().QueryContext(ctx, "SELECT item_id, version, at FROM looks WHERE person_id = ?", who.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var l Look
		if err := rows.Scan(&id, &l.Version, &l.At); err != nil {
			return nil, err
		}
		seen[id] = l
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	asks, err := s.Asks(ctx, who, "unseen", "")
	if err != nil {
		return nil, err
	}
	answers, ids := map[string]*Ask{}, []string{}
	for i, a := range asks { // the newest first
		if answers[a.Item] == nil {
			answers[a.Item] = &asks[i]
			ids = append(ids, a.Item)
		}
	}
	list, err := s.DB().QueryContext(ctx, "SELECT "+itemColumns+` LEFT JOIN looks l ON l.item_id = i.id AND l.person_id = ? LEFT JOIN json_each(?) m ON m.value = i.id
		WHERE i.space_id = ? AND i.trashed_at IS NULL AND (m.key IS NOT NULL OR i.latest > l.version OR l.version IS NULL AND i.updated_at > ?) ORDER BY i.updated_at DESC, i.id LIMIT 200`,
		who.ID, ranked(ids), who.Space, before(14*24*time.Hour))
	if err != nil {
		return nil, err
	}
	defer list.Close()
	out := []New{}
	for list.Next() {
		item, err := s.scanItem(list)
		if err != nil {
			return nil, err
		}
		out = append(out, New{Item: item, Seen: seen[item.ID].Version, Ask: answers[item.ID]})
	}
	if err := list.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if err := s.DB().QueryRowContext(ctx, "SELECT note FROM versions WHERE item_id = ? AND number = ?", out[i].ID, out[i].Latest).Scan(&out[i].Note); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// SeeAll notes that a person knows all there is.
func (s *Store) SeeAll(ctx context.Context, who Who) error {
	if who.Kind != "person" {
		return nil
	}
	return s.change(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO looks SELECT ?, id, latest, ? FROM items WHERE space_id = ? AND trashed_at IS NULL
			ON CONFLICT DO UPDATE SET version = max(version, excluded.version), at = excluded.at`, who.ID, now(), who.Space)
		return err
	})
}

// Outdated are the artifacts whose sources have changed since, newest first.
func (s *Store) Outdated(ctx context.Context, space string) ([]Item, error) {
	rows, err := s.DB().QueryContext(ctx, "SELECT "+itemColumns+` WHERE i.space_id = ? AND i.trashed_at IS NULL
		AND EXISTS (SELECT 1 FROM sources s WHERE s.item_id = i.id AND s.number = i.latest AND `+isChanged+`) ORDER BY i.updated_at DESC, i.id LIMIT 50`, space)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		i, err := s.scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// Now goes up with everything that happens in a space.
func (s *Store) Now(ctx context.Context, space string) (seq int64, err error) {
	err = s.DB().QueryRowContext(ctx, "SELECT coalesce(max(seq), 0) FROM events WHERE space_id = ?", space).Scan(&seq)
	return seq, err
}

// Recent opens belong to the signed-in reader, including on their other devices.
func (s *Store) Recent(ctx context.Context, who Who) ([]string, error) {
	rows, err := s.DB().QueryContext(ctx, "SELECT item_id FROM looks WHERE person_id=? AND at>? ORDER BY at DESC", who.ID, before(7*24*time.Hour))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
