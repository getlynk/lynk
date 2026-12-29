package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"
)

// File is one file in a version.
type File struct {
	Path   string `json:"path"`
	Digest string `json:"digest"` // sha256:... of the bytes
	Size   int64  `json:"size"`
	Type   string `json:"type"`
}

// Version is one state of an artifact.
type Version struct {
	Number   int             `json:"version"`
	Link     string          `json:"link"`
	Created  string          `json:"created_at"`
	By       string          `json:"by"`
	For      string          `json:"for,omitempty"`
	Brought  string          `json:"brought_back_by,omitempty"` // who published this old one again, if that is what it is
	Note     string          `json:"note,omitempty"`
	MadeWith json.RawMessage `json:"made_with,omitempty"` // what the program said about itself, not checked
	Recipe   string          `json:"recipe,omitempty"`    // how to make it again; only of the version that was asked for
	Entry    string          `json:"entry,omitempty"`
	Size     int64           `json:"size"`
	Digest   string          `json:"digest"`
	Purged   string          `json:"purged_at,omitempty"`
	Count    int             `json:"file_count"`
	Files    []File          `json:"files,omitempty"`   // like the recipe, and the next two
	Sources  []Source        `json:"sources,omitempty"` // what it was made from
	Changes  *Changes        `json:"changes,omitempty"` // against the version before
}

// Changes says which files are different from another version.
type Changes struct {
	Since   int      `json:"since"`
	Added   []string `json:"added,omitempty"`
	Changed []string `json:"changed,omitempty"`
	Removed []string `json:"removed,omitempty"`
	Same    int      `json:"same"`
}

// Compare lists what is different in the files of a version, against those of another.
func Compare(since int, before, after []File) *Changes {
	c, was := &Changes{Since: since}, map[string]string{}
	for _, f := range before {
		was[f.Path] = f.Digest
	}
	for _, f := range after {
		switch digest, ok := was[f.Path]; {
		case !ok:
			c.Added = append(c.Added, f.Path)
		case digest == f.Digest:
			c.Same++
		default:
			c.Changed = append(c.Changed, f.Path)
		}
		delete(was, f.Path)
	}
	for _, f := range before {
		if _, ok := was[f.Path]; ok {
			c.Removed = append(c.Removed, f.Path)
		}
	}
	return c
}

// Item is an artifact.
type Item struct {
	Expires   string    `json:"expires_at"`
	DeleteAt  string    `json:"delete_at,omitempty"`
	Remaining int       `json:"remaining_versions"`
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Link      string    `json:"link"`
	Latest    int       `json:"version"`
	Revision  int       `json:"revision"` // goes up with every change, also of the title
	Type      string    `json:"type"`
	Size      int64     `json:"size"`
	Files     int       `json:"files"`
	By        string    `json:"by"` // who made the first version
	For       string    `json:"for,omitempty"`
	Created   string    `json:"created_at"`
	Updated   string    `json:"updated_at"`
	Trashed   string    `json:"trashed_at,omitempty"`
	Outdated  bool      `json:"source_changed"`  // something the latest version was made from is different now
	Found     string    `json:"found,omitempty"` // where a search found it
	Versions  []Version `json:"versions,omitempty"`
	Space     string    `json:"-"`
	Entry     string    `json:"-"` // of the latest version
}

const itemColumns = `i.id, i.title, i.latest, i.revision, i.space_id, i.created_at, i.updated_at, coalesce(i.trashed_at, ''), v.size, p.name, coalesce(b.name, ''),
	(SELECT count(*) FROM version_files f WHERE f.item_id = i.id AND f.number = i.latest),
	coalesce((SELECT f.type FROM version_files f WHERE f.item_id = i.id AND f.number = i.latest AND f.path = v.entry), ''),
	EXISTS (SELECT 1 FROM sources s WHERE s.item_id = i.id AND s.number = i.latest AND ` + isChanged + `), v.entry, i.expires_at, i.delete_at, (SELECT count(*) FROM versions WHERE item_id=i.id AND purged_at IS NULL)
	FROM items i JOIN versions v ON v.item_id = i.id AND v.number = i.latest JOIN principals p ON p.id = i.created_by LEFT JOIN principals b ON b.id = p.acts_for`

func (s *Store) scanItem(row interface{ Scan(...any) error }) (Item, error) {
	var i Item
	err := row.Scan(&i.ID, &i.Title, &i.Latest, &i.Revision, &i.Space, &i.Created, &i.Updated, &i.Trashed, &i.Size, &i.By, &i.For, &i.Files, &i.Type, &i.Outdated, &i.Entry, &i.Expires, &i.DeleteAt, &i.Remaining)
	i.Link = s.PublicURL() + "/a/" + i.ID
	return i, err
}

// Query narrows a list down.
type Query struct {
	Find    string // in titles, names of files, notes, recipes and what is inside
	Trashed bool
	Opened  string // the id of a person: what they opened or what changed most recently comes first
	Limit   int
	Offset  int
}

// Items are the newest first, or what fits best first if something is looked for. `some` means that nothing has all the
// words, and these have some of them.
func (s *Store) Items(ctx context.Context, space string, q Query) (items []Item, total int, some bool, err error) {
	var hits []string
	like, args := "1", []any{}
	q.Find = oneLine(q.Find)
	if words := strings.Fields(q.Find); len(words) > 0 {
		if hits, some, err = s.search(ctx, space, q.Find); err != nil {
			return nil, 0, false, err
		}
		// The index knows words by how they start. In titles and names of files, any part of a word counts.
		for _, word := range words[:min(len(words), 10)] {
			part := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(word) + "%"
			like += ` AND (i.title LIKE ? ESCAPE '\' OR EXISTS (SELECT 1 FROM version_files f WHERE f.item_id = i.id AND f.number = i.latest AND f.path LIKE ? ESCAPE '\'))`
			args = append(args, part, part)
		}
	}
	where := " LEFT JOIN json_each(?) m ON m.value = i.id WHERE i.space_id = ? AND EXISTS (SELECT 1 FROM versions live WHERE live.item_id=i.id AND live.purged_at IS NULL) AND (i.trashed_at IS NOT NULL) = ? AND (m.key IS NOT NULL OR " + like + ")"
	args = append([]any{ranked(hits), space, q.Trashed}, args...)
	if err := s.DB().QueryRowContext(ctx, "SELECT count(*) FROM items i"+where, args...).Scan(&total); err != nil {
		return nil, 0, false, err
	}
	rows, err := s.DB().QueryContext(ctx, "SELECT "+itemColumns+where+` ORDER BY m.key IS NULL, m.key,
		max(i.updated_at, coalesce((SELECT l.at FROM looks l WHERE l.person_id = ? AND l.item_id = i.id), '')) DESC, i.id LIMIT ? OFFSET ?`, append(args, q.Opened, q.Limit, q.Offset)...)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()
	items = []Item{}
	for rows.Next() {
		i, err := s.scanItem(rows)
		if err != nil {
			return nil, 0, false, err
		}
		items = append(items, i)
	}
	if err := rows.Err(); err != nil || q.Find == "" {
		return items, total, some, err
	}
	return items, total, some, s.excerpts(ctx, items, q.Find)
}

// Item is one artifact with all its versions, newest first, and the files of version n, or of the latest for n = 0.
func (s *Store) Item(ctx context.Context, space, id string, n int) (Item, error) {
	tx, err := s.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true}) // so that all of it is from the same moment
	if err != nil {
		return Item{}, err
	}
	defer tx.Rollback()
	i, err := s.scanItem(tx.QueryRowContext(ctx, "SELECT "+itemColumns+" WHERE i.id = ? AND i.space_id = ?", id, space))
	if errors.Is(err, sql.ErrNoRows) {
		return i, ErrNotFound
	} else if err != nil {
		return i, err
	}
	if n == 0 {
		n = i.Latest
	}
	rows, err := tx.QueryContext(ctx, `SELECT v.number, v.created_at, p.name, coalesce(b.name, ''), coalesce(q.name, ''), v.note, v.made_with, CASE WHEN v.number = ? THEN v.recipe ELSE '' END, v.entry, v.size, v.digest, coalesce(v.purged_at, ''),
		(SELECT count(*) FROM version_files f WHERE f.item_id = v.item_id AND f.number = v.number)
		FROM versions v JOIN principals p ON p.id = v.made_by LEFT JOIN principals b ON b.id = p.acts_for LEFT JOIN principals q ON q.id = v.brought_by WHERE v.item_id = ? ORDER BY v.number DESC`, n, id)
	if err != nil {
		return i, err
	}
	defer rows.Close()
	at := map[int]int{}
	for rows.Next() {
		var v Version
		var with string
		if err := rows.Scan(&v.Number, &v.Created, &v.By, &v.For, &v.Brought, &v.Note, &with, &v.Recipe, &v.Entry, &v.Size, &v.Digest, &v.Purged, &v.Count); err != nil {
			return i, err
		}
		if with != "{}" {
			v.MadeWith = json.RawMessage(with)
		}
		v.Link = fmt.Sprintf("%s/v/%d", i.Link, v.Number)
		at[v.Number] = len(i.Versions)
		i.Versions = append(i.Versions, v)
	}
	if err := rows.Err(); err != nil {
		return i, err
	}
	shown, ok := at[n]
	if !ok {
		return i, ErrNotFound
	}
	if i.Versions[shown].Files, err = filesOf(ctx, tx, id, n); err != nil {
		return i, err
	}
	for _, before := range i.Versions[shown+1:] {
		if before.Purged != "" {
			continue
		}
		if i.Versions[shown].Purged == "" {
			old, err := filesOf(ctx, tx, id, before.Number)
			if err != nil {
				return i, err
			}
			i.Versions[shown].Changes = Compare(before.Number, old, i.Versions[shown].Files)
		}
		break
	}
	err = sourcesOf(ctx, tx, id, func(number int, src Source) {
		if number == n {
			i.Versions[shown].Sources = append(i.Versions[shown].Sources, src)
		}
	})
	return i, err
}

func filesOf(ctx context.Context, tx *sql.Tx, id string, n int) (out []File, err error) {
	rows, err := tx.QueryContext(ctx, "SELECT path, digest, size, type FROM version_files WHERE item_id = ? AND number = ? ORDER BY path", id, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f File
		if err := rows.Scan(&f.Path, &f.Digest, &f.Size, &f.Type); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Get returns version n, or the latest for n = 0.
func (i Item) Get(n int) (Version, error) {
	if n == 0 {
		n = i.Latest
	}
	for _, v := range i.Versions {
		if v.Number == n {
			return v, nil
		}
	}
	return Version{}, ErrNotFound
}

func (v Version) File(path string) (File, error) {
	for _, f := range v.Files {
		if f.Path == path {
			return f, nil
		}
	}
	return File{}, ErrNotFound
}

// Latest is the number of the newest version.
func (s *Store) Latest(ctx context.Context, space, id string) (n int, err error) {
	err = s.DB().QueryRowContext(ctx, "SELECT latest FROM items WHERE id = ? AND space_id = ?", id, space).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return n, err
}

func (s *Store) Rename(ctx context.Context, who Who, id, title string) error {
	title = oneLine(title)
	if title == "" || len(title) > 300 {
		return Bad("a title has 1 to 300 characters")
	}
	return s.touch(ctx, who, id, "rename", "UPDATE items SET title = ?, updated_at = ?, revision = revision + 1 WHERE id = ? AND space_id = ?", title, now(), id, who.Space)
}

// Trash hides an artifact for up to 30 days. Restore brings it back. Doing either twice is fine.
func (s *Store) Trash(ctx context.Context, who Who, id string) error {
	at := time.Now().UTC()
	return s.touch(ctx, who, id, "trash", "UPDATE items SET trashed_at = ?, delete_at = ?, revision = revision + 1 WHERE id = ? AND space_id = ? AND trashed_at IS NULL", at.Format(timeFormat), at.Add(trashLifetime).Format(timeFormat), id, who.Space)
}

func (s *Store) Restore(ctx context.Context, who Who, id string) error {
	return s.touch(ctx, who, id, "restore", "UPDATE items SET trashed_at = NULL, delete_at='', expires_at=CASE WHEN lifetime_ms=0 THEN '' ELSE strftime('%Y-%m-%dT%H:%M:%fZ',? + max(lifetime_ms,?)/1000.0,'unixepoch') END, revision = revision + 1 WHERE id = ? AND space_id = ? AND trashed_at IS NOT NULL", float64(time.Now().UnixMilli())/1000, defaultLifetime.Milliseconds(), id, who.Space)
}

func (s *Store) touch(ctx context.Context, who Who, id, action, query string, args ...any) error {
	return s.change(ctx, func(tx *sql.Tx) error {
		// What it was before stays in the log, so that a change can be undone.
		var title string
		var left int
		if err := tx.QueryRow("SELECT title, (SELECT count(*) FROM versions v WHERE v.item_id = items.id AND v.purged_at IS NULL) FROM items WHERE id = ? AND space_id = ?", id, who.Space).Scan(&title, &left); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		if left == 0 {
			return Bad("all of it was deleted for good")
		}
		r, err := tx.Exec(query, args...)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return nil // it was like that already
		}
		return record(tx, who, action, id, 0, map[string]any{"title_before": title})
	})
}

// FileOf is one file of one version, if the artifact is not in the trash or `trashed` allows that.
func (s *Store) FileOf(ctx context.Context, space, id string, n int, path string, trashed bool) (File, error) {
	path = norm.NFC.String(path)
	f := File{Path: path}
	err := s.DB().QueryRowContext(ctx, `SELECT f.digest, f.size, f.type FROM version_files f JOIN items i ON i.id = f.item_id
		WHERE f.item_id = ? AND f.number = ? AND f.path = ? AND f.space_id = ? AND (i.trashed_at IS NULL OR ?)`, id, n, path, space, trashed).
		Scan(&f.Digest, &f.Size, &f.Type)
	if errors.Is(err, sql.ErrNoRows) {
		return f, ErrNotFound
	}
	return f, err
}
