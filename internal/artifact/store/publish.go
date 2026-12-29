package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const maxFiles = 5000

// Draft is what a caller wants to publish. The bytes must be uploaded before.
type Draft struct {
	Expires  string          `json:"expires"`
	Keep     bool            `json:"keep"`
	Title    string          `json:"title"`
	Entry    string          `json:"entry"`
	Note     string          `json:"note"`
	MadeWith json.RawMessage `json:"made_with"`
	Recipe   *string         `json:"recipe"` // how to make it again; if it is not given, that of the version before
	Files    []File          `json:"files"`
	Base     int             `json:"base"`    // refuse if this is not the latest version any more; 0 accepts any
	Sources  []Source        `json:"sources"` // what it was made from
	Answers  string          `json:"answers"` // the ask this version answers
	Request  string          `json:"request"` // any key of the caller's; the same one again returns what it made the first time
	Back     int             `json:"back"`    // publish this version again: everything but the title, note and base comes from it
}

// bring fills a draft from an old version, and says who made that. It stays theirs: nobody else's name gets on a recipe
// they didn't write, the machine of its maker goes on watching its sources, and requests go to where it was made.
func (s *Store) bring(ctx context.Context, space, id string, d *Draft) (maker string, err error) {
	item, err := s.Item(ctx, space, id, d.Back)
	if err != nil {
		return "", err
	}
	v, err := item.Get(d.Back)
	if err != nil {
		return "", err
	}
	if v.Purged != "" {
		return "", Bad("its content was deleted for good")
	}
	for i := range v.Sources {
		v.Sources[i].Old = true
	}
	d.Files, d.Entry, d.MadeWith, d.Recipe, d.Sources = v.Files, v.Entry, v.MadeWith, &v.Recipe, v.Sources
	if d.Note == "" {
		d.Note = fmt.Sprintf("Back to version %d", d.Back)
	}
	return maker, s.DB().QueryRowContext(ctx, "SELECT made_by FROM versions WHERE item_id = ? AND number = ?", id, d.Back).Scan(&maker)
}

// Digest names the whole content of a version: SHA-256 over a line "HASH  PATH\n" for each file, sorted by path.
// Those lines are what sha256sum prints, so anyone can check it without this program.
func Digest(files []File) string {
	var b strings.Builder
	for _, f := range files {
		b.WriteString(strings.TrimPrefix(f.Digest, "sha256:") + "  " + f.Path + "\n")
	}
	return "sha256:" + hashOf(b.String())
}

// check cleans a draft up and refuses what could not be a folder on every system later.
func (d *Draft) check() error {
	d.Title = oneLine(d.Title)
	if len(d.Title) > 300 || len(d.Note) > 2000 || len(d.MadeWith) > 4000 || len(d.Request) > 100 || d.Recipe != nil && len(*d.Recipe) > 20000 {
		return Bad("too long: a title has at most 300 bytes, a note 2000, made_with 4000, a recipe 20000, request 100")
	}
	if len(d.MadeWith) == 0 || string(d.MadeWith) == "null" {
		d.MadeWith = json.RawMessage("{}")
	}
	if flat := map[string]string{}; json.Unmarshal(d.MadeWith, &flat) != nil { // programs that can't take deep nesting read it later
		return Bad("made_with must be a JSON object with only text in it")
	}
	if len(d.Files) == 0 || len(d.Files) > maxFiles {
		return Bad(fmt.Sprintf("an artifact has 1 to %d files", maxFiles))
	}
	seen := map[string]string{}
	for i := range d.Files {
		f := &d.Files[i]
		f.Path = norm.NFC.String(f.Path)
		if err := checkPath(f.Path); err != nil {
			return err
		}
		if !isDigest(f.Digest) {
			return Bad("not a digest, like sha256:...: " + f.Digest)
		}
		if f.Type == "" {
			f.Type = TypeOf(f.Path)
		} else if t, _, err := mime.ParseMediaType(f.Type); err != nil || len(t) > 100 {
			return Bad(fmt.Sprintf("not a type of file: %q", f.Type))
		} else {
			f.Type = t
		}
		// Macs and Windows see names that differ only in case as one file, and a file can't also be a folder.
		key := fold(f.Path)
		if other, ok := seen[key]; ok {
			return Bad(fmt.Sprintf("%q and %q would be the same file on a Mac", other, f.Path))
		}
		seen[key] = f.Path
	}
	for key, path := range seen {
		for i, c := range key {
			if c == '/' && seen[key[:i]] != "" {
				return Bad(fmt.Sprintf("%q is a file and also a folder of %q", seen[key[:i]], path))
			}
		}
	}
	d.Entry = norm.NFC.String(d.Entry)
	if d.Entry != "" && seen[fold(d.Entry)] != d.Entry {
		return Bad(fmt.Sprintf("there is no file %q to open first", d.Entry))
	}
	sort.Slice(d.Files, func(i, j int) bool { return d.Files[i].Path < d.Files[j].Path })
	return d.checkSources()
}

// oneLine takes out line breaks and other control characters, so that a title can't pretend to be more than one.
func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
}

// fold is what two names have in common if a Mac or Windows takes them for the same file.
func fold(name string) string { return norm.NFC.String(cases.Fold().String(norm.NFC.String(name))) }

func checkPath(p string) error {
	if p == "" || len(p) > 1000 || strings.ContainsRune(p, '\\') || strings.ContainsFunc(p, unicode.IsControl) {
		return Bad(fmt.Sprintf("not a usable file name: %q", p))
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." || len(part) > 255 {
			return Bad(fmt.Sprintf("not a usable file name: %q", p))
		}
		if fold(part) == ".git" { // git runs what is written in there, wherever it is downloaded to
			return Bad(fmt.Sprintf("the folder .git is not published: %q", p))
		}
	}
	return nil
}

// Publish makes a new artifact, or a new version of `id`. Identical content adds no version. An explicit expiry
// change still applies.
func (s *Store) Publish(ctx context.Context, who Who, id string, d Draft) (item Item, unchanged bool, err error) {
	maker, brought := who.ID, sql.NullString{}
	if d.Back != 0 {
		if maker, err = s.bring(ctx, who.Space, id, &d); err != nil {
			return Item{}, false, err
		}
		brought = sql.NullString{String: who.ID, Valid: true}
	}
	if err := d.check(); err != nil {
		return Item{}, false, err
	}
	d.Sources = slices.DeleteFunc(d.Sources, func(s Source) bool { return s.Kind == "artifact" && s.Ref == id }) // that a version follows the one before goes without saying
	digest := Digest(d.Files)
	err = s.change(ctx, func(tx *sql.Tx) error {
		if d.Request != "" {
			var made string
			err := tx.QueryRow("SELECT item_id FROM requests WHERE principal_id = ? AND request = ?", who.ID, d.Request).Scan(&made)
			if err == nil && id != "" && id != made {
				return Bad("this request key was used for another artifact")
			} else if err == nil {
				id = made // a retry
				return nil
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		// Sizes come from what is stored, not from what the caller says.
		var missing Missing
		var size int64
		for i := range d.Files {
			f := &d.Files[i]
			err := tx.QueryRow("SELECT size FROM objects WHERE space_id = ? AND digest = ?", who.Space, f.Digest).Scan(&f.Size)
			if errors.Is(err, sql.ErrNoRows) {
				missing = append(missing, f.Digest)
			} else if err != nil {
				return err
			}
			size += f.Size
		}
		if missing != nil {
			return missing
		}
		number, at, action, recipe := 1, now(), "create", ""
		detail := map[string]any{"digest": digest, "size": size, "files": len(d.Files), "sources": len(d.Sources)}
		if id == "" {
			if d.Title == "" {
				return Bad("give it a title")
			}
			if d.Base != 0 {
				return Bad("something new has no version to start from")
			}
			id = NewID()
			if _, err := tx.Exec("INSERT INTO items VALUES (?, ?, ?, 1, 1, ?, ?, ?, NULL, '', ?, '')", id, who.Space, d.Title, who.ID, at, at, defaultLifetime.Milliseconds()); err != nil {
				return err
			}
		} else {
			var title, was, entry, trashed string
			var latest int
			var restored bool
			err := tx.QueryRow(`SELECT i.title, i.latest, coalesce(i.trashed_at, ''), v.digest, v.entry, v.recipe, EXISTS(SELECT 1 FROM settings WHERE key = 'recovered/'||i.id AND CAST(value AS integer)=i.latest)
				FROM items i JOIN versions v ON v.item_id = i.id AND v.number = i.latest WHERE i.id = ? AND i.space_id = ?`, id, who.Space).Scan(&title, &latest, &trashed, &was, &entry, &recipe, &restored)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			} else if err != nil {
				return err
			}
			if trashed != "" {
				return Bad("it is in the trash; restore it first")
			}
			if d.Base != 0 && d.Base != latest {
				return Conflict{latest}
			}
			if d.Title == "" {
				d.Title = title
			}
			same := was == digest && entry == d.Entry && title == d.Title && d.Answers == "" && (d.Recipe == nil || *d.Recipe == recipe)
			if same {
				if same, err = sameSources(tx, who.Space, id, latest, d.Sources); err != nil {
					return err
				}
			}
			if same {
				if d.Keep || d.Expires != "" {
					if err := setDeadline(tx, id, at, d.Expires, d.Keep); err != nil {
						return err
					}
					if _, err := tx.Exec("UPDATE items SET revision=revision+1 WHERE id=?", id); err != nil {
						return err
					}
					if err := record(tx, who, "expiry", id, 0, map[string]any{"expires": d.Expires, "keep": d.Keep}); err != nil {
						return err
					}
				}
				unchanged = true
				return remember(tx, who, d.Request, id)
			}
			if title != d.Title {
				detail["title_before"] = title
			}
			number, action = latest+1, "update"
			if restored { // versions that came after the copy are lost, and links to their numbers must not lead to something else
				number = max(latest+100, int(time.Now().UnixMilli()))
				if _, err := tx.Exec("DELETE FROM settings WHERE key=?", "recovered/"+id); err != nil {
					return err
				}
			}
			if _, err := tx.Exec("UPDATE items SET latest = ?, title = ?, updated_at = ?, revision = revision + 1 WHERE id = ?", number, d.Title, at, id); err != nil {
				return err
			}
		}
		if err := setDeadline(tx, id, at, d.Expires, d.Keep); err != nil {
			return err
		}
		if d.Recipe != nil {
			recipe = strings.TrimSpace(*d.Recipe)
		}
		if _, err := tx.Exec("INSERT INTO versions VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, 0)", id, number, digest, d.Entry, size, d.Note, maker, string(d.MadeWith), recipe, at, brought); err != nil {
			return err
		}
		for _, f := range d.Files {
			if _, err := tx.Exec("INSERT INTO version_files VALUES (?, ?, ?, ?, ?, ?, ?)", id, number, f.Path, who.Space, f.Digest, f.Size, f.Type); err != nil {
				return err
			}
		}
		if err := addSources(tx, who.Space, id, number, d.Sources); err != nil {
			return err
		}
		if err := record(tx, who, action, id, number, detail); err != nil {
			return err
		}
		if err := remember(tx, who, d.Request, id); err != nil {
			return err
		}
		if d.Answers != "" {
			return setAsk(tx, who, d.Answers, id, "open taken", "done", "", d.Note, number)
		}
		return nil
	})
	if err != nil {
		return Item{}, false, err
	}
	item, err = s.Item(ctx, who.Space, id, 0)
	return item, unchanged, err
}

func remember(tx *sql.Tx, who Who, request, id string) error {
	if request == "" {
		return nil
	}
	_, err := tx.Exec("INSERT INTO requests VALUES (?, ?, ?, ?)", who.ID, request, id, now())
	return err
}
