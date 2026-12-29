package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Source is something a version was made from.
type Source struct {
	Kind    string `json:"kind"`  // artifact, file or web
	Ref     string `json:"ref"`   // an artifact's id, MACHINE:/PATH, or an address
	State   string `json:"state"` // how it was then: a version, a digest, a time
	Name    string `json:"name"`
	Now     string `json:"now,omitempty"`        // how it is now, if anyone knows
	Seen    string `json:"checked_at,omitempty"` // when a program last looked; empty if none ever did or can
	Changed bool   `json:"changed"`
	Old     bool   `json:"old,omitempty"` // in a draft: this is how it was once, not how it looks now
}

// isChanged compares a source s of an item i with how it is now. An artifact has moved on when it has a newer version,
// but nothing is out of date because of itself.
const isChanged = `CASE s.kind
	WHEN 'artifact' THEN EXISTS (SELECT 1 FROM items a WHERE a.id = s.ref AND a.space_id = i.space_id AND a.id <> i.id AND a.latest > CAST(s.state AS INTEGER))
	ELSE EXISTS (SELECT 1 FROM source_states n WHERE n.space_id = i.space_id AND n.kind = s.kind AND n.ref = s.ref AND n.state NOT IN ('', s.state)) END`

func (d *Draft) checkSources() error {
	if len(d.Sources) > 100 {
		return Bad("at most 100 sources")
	}
	for i := range d.Sources {
		s := &d.Sources[i]
		if s.Name == "" {
			s.Name = s.Ref
		}
		if s.Ref == "" || len(s.Ref) > 2000 || len(s.State) > 200 || len(s.Name) > 300 {
			return Bad("a source needs a ref of at most 2000 characters, a state of at most 200 and a name of at most 300")
		}
		switch s.Kind {
		case "artifact":
		case "file":
			if !isDigest(s.State) {
				return Bad("a file as a source needs its digest as state")
			}
		case "web":
			if !strings.HasPrefix(s.Ref, "https://") && !strings.HasPrefix(s.Ref, "http://") {
				return Bad("a web source is an address with https://")
			}
		default:
			return Bad("a source is an artifact, a file or web")
		}
	}
	return nil
}

func addSources(tx *sql.Tx, space, id string, number int, sources []Source) error {
	for i, s := range sources {
		if s.Kind == "artifact" {
			var latest int
			var title string
			err := tx.QueryRow("SELECT latest, title FROM items WHERE id = ? AND space_id = ?", s.Ref, space).Scan(&latest, &title)
			if errors.Is(err, sql.ErrNoRows) {
				return Bad("there is no artifact " + s.Ref + " to have made this from")
			} else if err != nil {
				return err
			}
			if s.State == "" {
				s.State = strconv.Itoa(latest)
			} else if n, err := strconv.Atoi(s.State); err != nil || n < 1 || n > latest {
				return Bad(fmt.Sprintf("%q has no version %s", title, s.State))
			}
			s.Name = title
		} else if s.Kind == "file" && !s.Old { // whoever publishes has just seen it
			if err := seen(tx, space, s.Kind, s.Ref, s.State); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("INSERT INTO sources VALUES (?, ?, ?, ?, ?, ?, ?)", id, number, i, s.Kind, s.Ref, s.State, s.Name); err != nil {
			return err
		}
	}
	return nil
}

// sameSources: does the latest version already say it was made from exactly these? Saying nothing changes nothing.
func sameSources(tx *sql.Tx, space, id string, number int, sources []Source) (bool, error) {
	if len(sources) == 0 {
		return true, nil
	}
	var count int
	if err := tx.QueryRow("SELECT count(*) FROM sources WHERE item_id = ? AND number = ?", id, number).Scan(&count); err != nil || count != len(sources) {
		return false, err
	}
	for i, s := range sources {
		var same bool
		err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM sources WHERE item_id = ? AND number = ? AND position = ? AND kind = ? AND ref = ? AND (kind = 'web' OR state = CASE
			WHEN ? != '' THEN ? ELSE (SELECT CAST(latest AS TEXT) FROM items WHERE id = ref AND space_id = ?) END))`, id, number, i, s.Kind, s.Ref, s.State, s.State, space).Scan(&same)
		if err != nil || !same {
			return false, err
		}
	}
	return true, nil
}

func seen(tx *sql.Tx, space, kind, ref, state string) error {
	_, err := tx.Exec("INSERT INTO source_states VALUES (?, ?, ?, ?, ?) ON CONFLICT DO UPDATE SET state = excluded.state, seen_at = excluded.seen_at", space, kind, ref, state, now())
	return err
}

func sourcesOf(ctx context.Context, tx *sql.Tx, id string, add func(number int, src Source)) error {
	rows, err := tx.QueryContext(ctx, `SELECT s.number, s.kind, s.ref, s.state, s.name, `+isChanged+`,
		CASE s.kind WHEN 'artifact' THEN coalesce((SELECT CAST(a.latest AS TEXT) FROM items a WHERE a.id = s.ref AND a.space_id = i.space_id), '')
		ELSE coalesce((SELECT n.state FROM source_states n WHERE n.space_id = i.space_id AND n.kind = s.kind AND n.ref = s.ref), '') END,
		coalesce((SELECT n.seen_at FROM source_states n WHERE n.space_id = i.space_id AND n.kind = s.kind AND n.ref = s.ref), '')
		FROM sources s JOIN items i ON i.id = s.item_id WHERE s.item_id = ? ORDER BY s.number, s.position`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var n int
		var src Source
		if err := rows.Scan(&n, &src.Kind, &src.Ref, &src.State, &src.Name, &src.Changed, &src.Now, &src.Seen); err != nil {
			return err
		}
		add(n, src)
	}
	return rows.Err()
}

// Watched lists the sources of a kind that latest versions made by the caller depend on, for a program that can see how
// they are now. Only the caller's own: nobody else gets to say which files a machine reads.
func (s *Store) Watched(ctx context.Context, who Who, kind string) ([]Source, error) {
	rows, err := s.DB().QueryContext(ctx, `SELECT DISTINCT s.kind, s.ref, coalesce(n.state, ''), coalesce(n.seen_at, '') FROM sources s JOIN items i ON i.id = s.item_id AND i.latest = s.number
		JOIN versions v ON v.item_id = s.item_id AND v.number = s.number AND v.made_by = ?
		LEFT JOIN source_states n ON n.space_id = i.space_id AND n.kind = s.kind AND n.ref = s.ref
		WHERE i.space_id = ? AND i.trashed_at IS NULL AND s.kind = ? ORDER BY s.ref`, who.ID, who.Space, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Source{}
	for rows.Next() {
		var src Source
		if err := rows.Scan(&src.Kind, &src.Ref, &src.Now, &src.Seen); err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

// Seen notes how a source outside looks now, with an empty state if it is gone. Only sources that something here was
// made from are kept.
func (s *Store) Seen(ctx context.Context, who Who, src Source) error {
	return s.change(ctx, func(tx *sql.Tx) error {
		var known bool
		var was string
		err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM sources s JOIN items i ON i.id = s.item_id JOIN versions v ON v.item_id = s.item_id AND v.number = s.number
			WHERE i.space_id = ?1 AND s.kind = ?2 AND s.ref = ?3 AND v.made_by = ?4),
			coalesce((SELECT state FROM source_states WHERE space_id = ?1 AND kind = ?2 AND ref = ?3), '')`, who.Space, src.Kind, src.Ref, who.ID).Scan(&known, &was)
		if err != nil {
			return err
		}
		if !known || src.Kind == "artifact" || len(src.State) > 200 {
			return Bad("you made nothing from that")
		}
		if err := seen(tx, who.Space, src.Kind, src.Ref, src.State); err != nil {
			return err
		}
		if was == src.State {
			return nil
		}
		return record(tx, who, "source.changed", "", 0, map[string]any{"kind": src.Kind, "ref": src.Ref, "state": src.State})
	})
}
