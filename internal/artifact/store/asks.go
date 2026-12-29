package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Ask is a person's wish for an artifact.
type Ask struct {
	ID       string  `json:"id"`
	Item     string  `json:"item"`
	Title    string  `json:"title"`
	Link     string  `json:"link"`
	Version  int     `json:"version"` // what they were looking at
	By       string  `json:"by"`
	Yours    bool    `json:"yours"` // the caller, or the person they act for, asked this
	At       string  `json:"at"`
	Text     string  `json:"text"`
	State    string  `json:"state"` // open, taken, done, declined
	TakenBy  string  `json:"taken_by,omitempty"`
	Place    string  `json:"place,omitempty"`
	Answer   string  `json:"answer,omitempty"`
	Answered int     `json:"answered_in,omitempty"`
	Changed  string  `json:"changed_at"`
	Stuck    bool    `json:"stuck"` // nothing has happened for longer than it should take
	Made     Version `json:"made"`  // who made the version they looked at, and with what
	Mine     bool    `json:"mine"`  // the caller made that version; only then is what made_with says its own word
}

func (s *Store) Ask(ctx context.Context, who Who, item string, version int, text string) (id string, err error) {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 4000 {
		return "", Bad("write what should change, in at most 4000 characters")
	}
	id = NewID()
	return id, s.change(ctx, func(tx *sql.Tx) error {
		var ok bool
		err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM items i JOIN versions v ON v.item_id = i.id WHERE i.id = ? AND i.space_id = ? AND i.trashed_at IS NULL AND v.number = ? AND v.purged_at IS NULL)", item, who.Space, version).Scan(&ok)
		if err != nil {
			return err
		} else if !ok {
			return ErrNotFound
		}
		at := now()
		if _, err := tx.Exec("INSERT INTO asks (id, space_id, item_id, version, asked_by, asked_at, text, state, changed_at) VALUES (?, ?, ?, ?, ?, ?, ?, 'open', ?)", id, who.Space, item, version, who.ID, at, text, at); err != nil {
			return err
		}
		return record(tx, who, "ask", item, version, map[string]any{"ask": id})
	})
}

// Asks lists them, the newest first: all, or those in one state. `waiting` are the open and taken ones, and `unseen`
// what became of the caller's own since they last looked.
func (s *Store) Asks(ctx context.Context, who Who, state, item string) ([]Ask, error) {
	rows, err := s.DB().QueryContext(ctx, `SELECT a.id, a.item_id, i.title, a.version, p.name, a.asked_by = ?1, a.asked_at, a.text, a.state, coalesce(t.name, ''), a.place, a.answer, coalesce(a.answered_in, 0), a.changed_at,
		m.name, coalesce(b.name, ''), v.made_with, v.recipe, v.created_at, v.made_by = ?2
		FROM asks a JOIN items i ON i.id = a.item_id JOIN principals p ON p.id = a.asked_by LEFT JOIN principals t ON t.id = a.taken_by
		JOIN versions v ON v.item_id = a.item_id AND v.number = a.version JOIN principals m ON m.id = v.made_by LEFT JOIN principals b ON b.id = m.acts_for
		WHERE a.space_id = ?3 AND (?5 = '' OR a.item_id = ?5) AND (?4 = '' OR i.trashed_at IS NULL AND CASE ?4 WHEN 'waiting' THEN a.state IN ('open', 'taken')
			WHEN 'unseen' THEN a.asked_by = ?1 AND a.state IN ('done', 'declined') AND a.changed_at > coalesce((SELECT l.at FROM looks l WHERE l.person_id = ?1 AND l.item_id = a.item_id), '')
			ELSE a.state = ?4 END) ORDER BY a.asked_at DESC LIMIT 1000`, who.person, who.ID, who.Space, state, item)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Ask{}
	for rows.Next() {
		var a Ask
		var with string
		if err := rows.Scan(&a.ID, &a.Item, &a.Title, &a.Version, &a.By, &a.Yours, &a.At, &a.Text, &a.State, &a.TakenBy, &a.Place, &a.Answer, &a.Answered, &a.Changed,
			&a.Made.By, &a.Made.For, &with, &a.Made.Recipe, &a.Made.Created, &a.Mine); err != nil {
			return nil, err
		}
		a.Link = s.PublicURL() + "/a/" + a.Item
		a.Stuck = a.State == "open" && a.Changed < before(10*time.Minute) || a.State == "taken" && a.Changed < before(3*time.Hour)
		a.Made.Number, a.Made.MadeWith = a.Version, []byte(with)
		out = append(out, a)
	}
	return out, rows.Err()
}

// SetAsk moves an ask along. Taking one works for one caller only, who may take it again to say where it is worked on.
func (s *Store) SetAsk(ctx context.Context, who Who, id, state, place, answer string) error {
	from := map[string]string{"taken": "open", "open": "taken", "done": "open taken", "declined": "open taken"}[state]
	if from == "" {
		return Bad("state is taken, open, done or declined")
	}
	if len(place) > 500 || len(answer) > 4000 {
		return Bad("too long: place has at most 500 characters, answer 4000")
	}
	return s.change(ctx, func(tx *sql.Tx) error { return setAsk(tx, who, id, "", from, state, place, answer, 0) })
}

// setAsk needs `about` to be what the ask is about, unless it is empty.
func setAsk(tx *sql.Tx, who Who, id, about, from, state, place, answer string, version int) error {
	var item, was, taker string
	err := tx.QueryRow("SELECT item_id, state, coalesce(taken_by, '') FROM asks WHERE id = ? AND space_id = ?", id, who.Space).Scan(&item, &was, &taker)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if about != "" && about != item {
		return Bad("that ask is about something else: " + item)
	}
	if !strings.Contains(from, was) && !(state == "taken" && was == "taken" && taker == who.ID) {
		return Bad("this ask is already " + was)
	}
	if _, err := tx.Exec(`UPDATE asks SET state = ?, taken_by = CASE WHEN ? = 'open' THEN NULL ELSE coalesce(taken_by, ?) END,
		place = CASE WHEN ? = '' THEN place ELSE ? END, answer = ?, answered_in = nullif(?, 0), changed_at = ? WHERE id = ?`, state, state, who.ID, place, place, answer, version, now(), id); err != nil {
		return err
	}
	return record(tx, who, "ask."+state, item, version, map[string]any{"ask": id})
}

// Delivered acknowledges only this pending assignment. A reply, reopen or
// retry can race the agent's response. Keep that later state in that case.
func (s *Store) Delivered(ctx context.Context, maker Who, ask Ask, thread string) error {
	if thread == "" || len(thread) > 500 {
		return Bad("missing or invalid thread")
	}
	return s.change(ctx, func(tx *sql.Tx) error {
		r, e := tx.Exec("UPDATE asks SET place=?,taken_by=?,changed_at=? WHERE id=? AND space_id=? AND state='taken' AND place=? AND changed_at=?", thread, maker.ID, now(), ask.ID, maker.Space, "pending/"+maker.Name, ask.Changed)
		if e != nil {
			return e
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return nil
		}
		return record(tx, maker, "ask.taken", ask.Item, ask.Version, map[string]any{"ask": ask.ID})
	})
}
