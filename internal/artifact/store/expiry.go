package store

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"
)

const month = 30 * 24 * time.Hour

// A date sets the first deadline. Keep the interval so a new version gets as much time.
func deadline(at time.Time, expires string, keep bool, previous int64) (string, int64, error) {
	if keep && expires != "" {
		return "", 0, Bad("choose either keep or expires")
	}
	var end time.Time
	switch {
	case keep:
		return "", 0, nil
	case expires == "":
		if previous == 0 {
			return "", 0, nil
		}
		end = at.Add(time.Duration(previous) * time.Millisecond)
	default:
		if days, err := strconv.Atoi(strings.TrimSuffix(expires, "d")); err == nil && strings.HasSuffix(expires, "d") && days > 0 && days <= 3650 {
			end = at.Add(time.Duration(days) * 24 * time.Hour)
			break
		}
		date, err := time.Parse(time.DateOnly, expires)
		if err != nil || !date.After(at) || date.After(at.Add(time.Duration(1<<63-1))) {
			return "", 0, Bad("choose a number of days up to 3650, such as 7d, or a future date (YYYY-MM-DD, UTC)")
		}
		end = date
	}
	return end.Format(timeFormat), end.Sub(at).Milliseconds(), nil
}

func setDeadline(tx *sql.Tx, id, at, expires string, keep bool) error {
	var interval int64
	if err := tx.QueryRow("SELECT lifetime_ms FROM items WHERE id=?", id).Scan(&interval); err != nil {
		return err
	}
	start, err := time.Parse(timeFormat, at)
	if err != nil {
		return err
	}
	end, interval, err := deadline(start, expires, keep, interval)
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE items SET expires_at=?, lifetime_ms=? WHERE id=?", end, interval, id)
	return err
}

func (s *Store) SetExpiry(ctx context.Context, who Who, id, expires string, keep bool) error {
	if !keep && expires == "" {
		return Bad("give an expiry date or choose keep")
	}
	return s.change(ctx, func(tx *sql.Tx) error {
		r, err := tx.Exec("UPDATE items SET revision=revision+1 WHERE id=? AND space_id=? AND trashed_at IS NULL", id, who.Space)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		if err := setDeadline(tx, id, now(), expires, keep); err != nil {
			return err
		}
		return record(tx, who, "expiry", id, 0, map[string]any{"expires": expires, "keep": keep})
	})
}

// Expire rechecks each revision under the writer lock. A concurrent keep, publish or restore wins.
func (s *Store) Expire(ctx context.Context, at time.Time) error {
	stamp := at.UTC().Format(timeFormat)
	rows, err := s.DB().QueryContext(ctx, `SELECT space_id,id,revision,trashed_at IS NOT NULL FROM items
 WHERE (trashed_at IS NULL AND expires_at!='' AND expires_at<=?) OR (trashed_at IS NOT NULL AND delete_at!='' AND delete_at<=?)`, stamp, stamp)
	if err != nil {
		return err
	}
	type due struct {
		space, id string
		revision  int
		trash     bool
	}
	var work []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.space, &d.id, &d.revision, &d.trash); err != nil {
			rows.Close()
			return err
		}
		work = append(work, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, d := range work {
		who := Who{Space: d.space, ID: "expiry"}
		if d.trash {
			_, err = s.DeleteTrash(ctx, who, d.id, d.revision)
		} else {
			err = s.touch(ctx, who, d.id, "expire", "UPDATE items SET trashed_at=?,delete_at=?,revision=revision+1 WHERE id=? AND revision=? AND trashed_at IS NULL", stamp, at.UTC().Add(month).Format(timeFormat), d.id, d.revision)
		}
		if err != nil && err != ErrNotFound {
			return err
		}
	}
	return nil
}
