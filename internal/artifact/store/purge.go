package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// Purge deletes the content of a version for good, or of all versions for n = 0. It is the one way to lose
// something: for a published secret, or a person's right to be forgotten. A marker stays: that the version existed,
// when and by whom. Backups forget it when their last copy from before the purge expires. It returns the titles of other
// artifacts that still hold some of the same files.
func (s *Store) Purge(ctx context.Context, who Who, id string, n int) (still []string, err error) {
	return s.purge(ctx, who, id, n, 0)
}

// DeleteTrash only accepts the exact trashed revision the person confirmed.
func (s *Store) DeleteTrash(ctx context.Context, who Who, id string, revision int) ([]string, error) {
	if revision < 1 {
		return nil, Bad("refresh the trash and try again")
	}
	return s.purge(ctx, who, id, 0, revision)
}

func (s *Store) purge(ctx context.Context, who Who, id string, n, revision int) (still []string, err error) {
	err = s.changeThen(ctx, func(tx *sql.Tx) error {
		if revision > 0 {
			var ok bool
			if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM items WHERE id=? AND space_id=? AND trashed_at IS NOT NULL AND revision=?)", id, who.Space, revision).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return ErrNotFound
			}
		}
		var latest, count int
		err := tx.QueryRow("SELECT latest, (SELECT count(*) FROM versions v WHERE v.item_id = i.id) FROM items i WHERE id = ? AND space_id = ?", id, who.Space).Scan(&latest, &count)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		if n == latest && count > 1 {
			return Bad("this is the latest version; publish a clean one first, then purge this one, or purge all of it")
		}
		if n == latest {
			n = 0 // the only one there is
		}
		rows, err := tx.Query("SELECT DISTINCT digest FROM version_files WHERE item_id = ? AND (? = 0 OR number = ?)", id, n, n)
		if err != nil {
			return err
		}
		var digests []string
		for rows.Next() {
			var d string
			if err := rows.Scan(&d); err != nil {
				rows.Close()
				return err
			}
			digests = append(digests, d)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		r, err := tx.Exec("UPDATE versions SET purged_at = ?, from_trash=?, digest = '', size = 0, note = '', made_with = '{}', recipe = '', entry = '' WHERE item_id = ? AND (? = 0 OR number = ?) AND purged_at IS NULL", now(), revision > 0, id, n, n)
		if err != nil {
			return err
		}
		if k, _ := r.RowsAffected(); k == 0 {
			return ErrNotFound
		}
		if _, err := tx.Exec("DELETE FROM version_files WHERE item_id = ? AND (? = 0 OR number = ?)", id, n, n); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM sources WHERE item_id = ? AND (? = 0 OR number = ?)", id, n, n); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM source_states WHERE space_id = ? AND NOT EXISTS (SELECT 1 FROM sources s JOIN items i ON i.id = s.item_id WHERE i.space_id = source_states.space_id AND s.kind = source_states.kind AND s.ref = source_states.ref)", who.Space); err != nil {
			return err
		}
		if still, err = holders(tx, who.Space, digests); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE asks SET text = '', answer = '', state = CASE WHEN state IN ('open', 'taken') THEN 'declined' ELSE state END WHERE item_id = ?1 AND (?2 = 0 OR version = ?2 OR answered_in = ?2)", id, n); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM event_details WHERE (space_id, seq) IN (SELECT space_id, seq FROM events WHERE item_id = ? AND (? = 0 OR version = ?))", id, n, n); err != nil {
			return err
		}
		if n == 0 {
			_, err = tx.Exec("UPDATE items SET title = '(deleted for good)', expires_at='',delete_at='', trashed_at = coalesce(trashed_at, ?), revision = revision + 1 WHERE id = ?", now(), id)
		} else {
			_, err = tx.Exec("UPDATE items SET revision = revision + 1 WHERE id = ?", id)
		}
		if err != nil {
			return err
		}
		if err := dropUnused(tx, who.Space, digests); err != nil {
			return err
		}
		if revision > 0 {
			return record(tx, who, "trash.delete", id, n, nil)
		}
		return record(tx, who, "purge", id, n, nil)
	}, s.finishRemovals)
	if err != nil {
		return still, err
	}
	// This may have to wait for those who read, so nobody waits for this.
	return still, errors.Join(s.emptyJournal(), s.forgetWords(id))
}

// emptyJournal is needed after a purge. SQLite writes over what it deletes, but old pages stay in its journal until that
// is emptied, which can't happen while someone reads.
func (s *Store) emptyJournal() error {
	// Concurrent TRUNCATE checkpoints return busy immediately, even with a busy timeout.
	s.checkpoint.Lock()
	defer s.checkpoint.Unlock()
	for range 5 {
		var busy, pages, moved int
		if err := s.DB().QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &pages, &moved); err != nil {
			return err
		}
		if busy == 0 {
			return nil
		}
	}
	return Bad("it is deleted, but someone has been reading for so long that a trace of it is left in the database's journal. Restart the server to remove that too")
}

// holders lists the versions that hold any of these objects, as "TITLE, version N".
func holders(tx *sql.Tx, space string, digests []string) ([]string, error) {
	list, _ := json.Marshal(digests)
	rows, err := tx.Query(`SELECT DISTINCT i.title || ', version ' || f.number FROM version_files f JOIN items i ON i.id = f.item_id
		WHERE f.space_id = ? AND f.digest IN (SELECT value FROM json_each(?)) ORDER BY 1 LIMIT 100`, space, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
