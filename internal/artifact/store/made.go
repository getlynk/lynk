package store

import (
	"context"
	"errors"
	"path/filepath"
)

// What the package made needs to know: it makes documents visible, and the words it finds in them are for the search here.

// MadeDir is where that keeps things. finishRemovals takes them away together with the document.
func (s *Store) MadeDir() string { return filepath.Join(s.dir, "made") }

// Full says that there is no room for anything more.
func (s *Store) Full() bool {
	left, err := free(s.dir)
	return err != nil || left < s.MinFree
}

// Entries are the files that open first, of everything as it is now, the newest first.
func (s *Store) Entries(ctx context.Context) (spaces []string, files []File, err error) {
	rows, err := s.DB().QueryContext(ctx, `SELECT f.space_id, f.path, f.digest, f.size, f.type FROM items i JOIN versions v ON v.item_id = i.id AND v.number = i.latest
		JOIN version_files f ON f.item_id = i.id AND f.number = i.latest AND f.path = v.entry WHERE i.trashed_at IS NULL ORDER BY i.updated_at DESC`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var space string
		var f File
		if err := rows.Scan(&space, &f.Path, &f.Digest, &f.Size, &f.Type); err != nil {
			return nil, nil, err
		}
		spaces, files = append(spaces, space), append(files, f)
	}
	return spaces, files, rows.Err()
}

// ReadAgain is for when more is known about what some bytes say than before: the next search takes them in again.
func (s *Store) ReadAgain(space, digest string) error {
	return s.index.use(context.Background(), func() error {
		rows, err := s.DB().Query("SELECT DISTINCT item_id FROM version_files WHERE space_id = ? AND digest = ?", space, digest)
		if err != nil {
			return err
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		_, err = s.index.db.Exec("UPDATE seen SET revision = -1 WHERE item_id IN (SELECT value FROM json_each(?))", ranked(ids))
		return errors.Join(rows.Err(), err)
	})
}
