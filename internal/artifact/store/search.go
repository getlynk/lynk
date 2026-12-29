package store

import (
	"archive/zip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/unicode/norm"
	"modernc.org/sqlite"
)

// The words of everything published, to find it by. They are in a file of their own that is not backed up, because it
// can be made again at any time: each search first takes in what has another revision than when it was read.
//
// What is read here was written by others, perhaps to keep this busy. So every step is one pass over the text, and each
// item has a limit on what is read, unpacked and kept.
type index struct {
	turn chan struct{} // one at a time. It holds a value while someone is at it
	file string
	db   *sql.DB
}

const (
	maxRead   = 4 << 20   // bytes read and unpacked for one item
	maxWords  = 256 << 10 // bytes kept of its contents
	maxAbout  = 100 << 10 // and of its notes, recipe and names
	maxOffice = 20 << 20  // a larger Office file is not opened: only its list of parts can take several times that in memory
)

const indexSchema = `
CREATE TABLE seen (id INTEGER PRIMARY KEY, item_id TEXT NOT NULL UNIQUE, revision INTEGER NOT NULL) STRICT;
CREATE VIRTUAL TABLE words USING fts5 (space_id UNINDEXED, title, about, content, tokenize = "unicode61 remove_diacritics 2", prefix = '2 3');
INSERT INTO words (words, rank) VALUES ('secure-delete', 1), ('rank', 'bm25(0, 10, 4, 1)');
PRAGMA user_version = 3`

func openIndex(file string) (*index, error) {
	x := &index{turn: make(chan struct{}, 1), file: file}
	if err := x.connect(); err != nil {
		return nil, err
	}
	var have int
	if err := x.db.QueryRow("PRAGMA user_version").Scan(&have); err == nil && have == 3 {
		return x, nil
	}
	return x, x.startAgain() // new, damaged or from another version of this program
}

func (x *index) connect() (err error) {
	x.db, err = sql.Open("sqlite", "file:"+(&url.URL{Path: x.file}).EscapedPath()+"?_txlock=immediate&_pragma=busy_timeout(10000)&_pragma=journal_mode(TRUNCATE)&_pragma=synchronous(OFF)&_pragma=secure_delete(1)")
	if err == nil {
		x.db.SetMaxOpenConns(1)
	}
	return err
}

func (x *index) startAgain() error {
	x.db.Close()
	for _, end := range []string{"", "-journal", "-wal", "-shm"} {
		if err := os.Remove(x.file + end); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := x.connect(); err != nil {
		return err
	}
	_, err := x.db.Exec(indexSchema)
	return err
}

// use waits for its turn. A damaged file is thrown away and filled again.
func (x *index) use(ctx context.Context, do func() error) error {
	select {
	case x.turn <- struct{}{}:
		defer func() { <-x.turn }()
	case <-ctx.Done():
		return ctx.Err()
	}
	err := do()
	if damaged := (*sqlite.Error)(nil); errors.As(err, &damaged) && (damaged.Code()&0xff == 11 || damaged.Code()&0xff == 26) {
		if err := x.startAgain(); err != nil {
			return err
		}
		return do()
	}
	return err
}

// catchUp reads what is new or different since the last time.
func (s *Store) catchUp(ctx context.Context) error {
	seen, err := s.revisions(ctx, s.index.db, "SELECT item_id, revision FROM seen")
	if err != nil {
		return err
	}
	have, err := s.revisions(ctx, s.DB(), "SELECT id, revision FROM items")
	if err != nil {
		return err
	}
	for id, revision := range have {
		if was, ok := seen[id]; !ok || was != revision {
			// Each item is finished even if whoever asked has left, so that the next one gets further.
			if err := errors.Join(ctx.Err(), s.takeIn(context.WithoutCancel(ctx), id)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) revisions(ctx context.Context, db *sql.DB, query string) (map[string]int, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

func (s *Store) takeIn(ctx context.Context, id string) error {
	var space string
	if err := s.DB().QueryRowContext(ctx, "SELECT space_id FROM items WHERE id = ?", id).Scan(&space); err != nil {
		return err
	}
	item, err := s.Item(ctx, space, id, 0)
	if err != nil {
		return err
	}
	v, err := item.Get(0)
	if err != nil {
		return err
	}
	about, content := []string{v.Recipe}, []string{}
	for _, src := range v.Sources {
		about = append(about, src.Name)
	}
	for _, v := range item.Versions {
		about = append(about, v.Note)
	}
	left, room := maxRead, maxWords
	for _, f := range v.Files {
		about = append(about, f.Path)
		if left > 0 && room > 0 {
			text, _ := s.TextOf(space, f, room, &left)
			content, room = append(content, text), room-len(text)
		}
	}
	tx, err := s.index.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var row int64
	if err := tx.QueryRow("INSERT INTO seen (item_id, revision) VALUES (?, ?) ON CONFLICT (item_id) DO UPDATE SET revision = excluded.revision RETURNING id", id, item.Revision).Scan(&row); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM words WHERE rowid = ?", row); err != nil {
		return err
	}
	if v.Purged == "" {
		if _, err := tx.Exec("INSERT INTO words (rowid, space_id, title, about, content) VALUES (?, ?, ?, ?, ?)", row, space, item.Title, upTo(strings.Join(about, "\n"), maxAbout), strings.Join(content, "\n")); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// forgetWords is part of a purge, so nothing of it may stay in the file. The journal is empty after every write.
func (s *Store) forgetWords(id string) error {
	return s.index.use(context.Background(), func() error {
		_, err := s.index.db.Exec("DELETE FROM words WHERE rowid = (SELECT id FROM seen WHERE item_id = ?)", id)
		_, err2 := s.index.db.Exec("DELETE FROM seen WHERE item_id = ?", id)
		return errors.Join(err, err2)
	})
}

// search returns the best ones first: those with all the words, or else, and then it says so, with some of them.
func (s *Store) search(ctx context.Context, space, find string) (ids []string, some bool, err error) {
	var words []string
	for _, w := range strings.Fields(find) {
		if strings.ContainsFunc(w, inWord) && len(words) < 20 {
			words = append(words, `"`+strings.ReplaceAll(w, `"`, `""`)+`"*`)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err = s.index.use(ctx, func() (err error) {
		if err := s.catchUp(ctx); err != nil || len(words) == 0 {
			return err
		}
		if ids, err = s.match(ctx, space, strings.Join(words, " AND ")); err == nil && len(ids) == 0 {
			ids, err = s.match(ctx, space, strings.Join(words, " OR "))
			some = len(ids) > 0
		}
		return err
	})
	return ids, some, err
}

func (s *Store) match(ctx context.Context, space, query string) (ids []string, err error) {
	rows, err := s.index.db.QueryContext(ctx, "SELECT s.item_id FROM words JOIN seen s ON s.id = words.rowid WHERE words MATCH ? AND words.space_id = ? ORDER BY words.rank LIMIT 1000", query, space)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// excerpts fills in where in each item the words are.
func (s *Store) excerpts(ctx context.Context, items []Item, find string) error {
	if len(items) == 0 {
		return nil
	}
	words := []string{}
	for _, t := range tokens(find) {
		words = append(words, simple(find[t[0]:t[1]]))
	}
	return s.index.use(ctx, func() error {
		for i := range items {
			var text string
			err := s.index.db.QueryRowContext(ctx, "SELECT content || char(10) || about FROM words JOIN seen s ON s.id = words.rowid WHERE s.item_id = ?", items[i].ID).Scan(&text)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			items[i].Found = strings.TrimSpace(lines.ReplaceAllString(around(text, words), " · "))
		}
		return nil
	})
}

var lines = regexp.MustCompile(`\s*\|(?:[\s|]|:?-{3,}:?)*`) // of a table

func inWord(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Mn, r)
}

// tokens says where each word of a text starts and ends.
func tokens(text string) (out [][2]int) {
	start := -1
	for i, r := range text {
		if in := inWord(r); in && start < 0 {
			start = i
		} else if !in && start >= 0 {
			out, start = append(out, [2]int{start, i}), -1
		}
	}
	if start >= 0 {
		out = append(out, [2]int{start, len(text)})
	}
	return out
}

// simple is a word without accents and capitals, as the index compares it.
func simple(word string) string {
	if strings.ContainsFunc(word, func(r rune) bool { return r >= utf8.RuneSelf }) {
		word = strings.Map(func(r rune) rune {
			if unicode.Is(unicode.Mn, r) {
				return -1
			}
			return r
		}, norm.NFD.String(word))
	}
	return strings.ToLower(word)
}

// around is the piece of a text where most of the words are close to each other.
func around(text string, words []string) string {
	const wide = 16
	at := tokens(text)
	last := make([]int, len(words)) // the newest place of each word, plus 1
	best, from := 0, 0
	for i, t := range at {
		part, hit := simple(text[t[0]:min(t[1], t[0]+100)]), false
		for k, w := range words {
			if strings.HasPrefix(part, w) {
				last[k], hit = i+1, true
			}
		}
		if !hit {
			continue
		}
		n, first := 0, i
		for _, p := range last {
			if p > 0 && p-1 > i-wide {
				n, first = n+1, min(first, p-1)
			}
		}
		if n > best {
			best, from = n, first
		}
		if best == len(words) {
			break
		}
	}
	if best == 0 {
		return ""
	}
	start, end := max(at[max(from-4, 0)][0], at[from][0]-100, 0), at[min(from+wide, len(at)-1)][1]
	end = min(end, start+300)
	out := oneLine(strings.ToValidUTF8(text[start:end], ""))
	if start > 0 {
		out = "… " + out
	}
	if end < len(text) {
		out += " …"
	}
	return out
}

// breaks are the parts of a page or Office file that keep words apart. Others, such as <b>, can be inside a word.
var breaks = map[string]string{"td": " ", "th": " ", "button": " ", "option": " ", "label": " ", "text": " ", "tspan": " ", "input": " ", "img": " ", "w:tab": " ", "a:tab": " "}

func init() {
	for _, name := range strings.Fields("p div h1 h2 h3 h4 h5 h6 li tr br hr table section article header footer nav main aside ul ol dl dt dd pre blockquote figure figcaption title details summary form svg w:p w:br a:p a:br si") {
		breaks[name] = "\n"
	}
}

// plain is what a reader sees of a page, without how it looks. It goes over the text once and never back.
func plain(markup string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(markup, '<')
		if i < 0 || i == len(markup)-1 {
			b.WriteString(markup)
			break
		}
		b.WriteString(markup[:i])
		markup = markup[i+1:]
		c := markup[0]
		if !(c == '/' || c == '!' || c == '?' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			b.WriteByte('<') // not a tag, such as in 1 < 2
			continue
		}
		if strings.HasPrefix(markup, "!--") {
			_, rest, ok := strings.Cut(markup[1:], "-->")
			if b.WriteByte(' '); !ok {
				break
			}
			markup = rest
			continue
		}
		name := strings.TrimPrefix(markup[:min(len(markup), 20)], "/")
		if i := strings.IndexFunc(name, func(r rune) bool { return r == '>' || r == '/' || unicode.IsSpace(r) }); i >= 0 {
			name = name[:i]
		}
		name = strings.ToLower(name)
		end := endOfTag(markup)
		b.WriteString(breaks[name])
		markup = markup[min(end+1, len(markup)):]
		if c != '/' && (name == "script" || name == "style" || name == "template") {
			for {
				i := strings.Index(markup, "</")
				if i < 0 {
					markup = ""
					break
				}
				if markup = markup[i+2:]; len(markup) >= len(name) && strings.EqualFold(markup[:len(name)], name) {
					markup = markup[min(endOfTag(markup)+1, len(markup)):]
					break
				}
			}
			b.WriteByte(' ')
		}
	}
	lines := strings.Split(html.UnescapeString(b.String()), "\n")
	kept := lines[:0]
	for _, line := range lines {
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

// endOfTag finds the > that ends a tag, and not one inside quotes.
func endOfTag(s string) int {
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '>':
			return i
		case (c == '"' || c == '\'') && i > 0 && s[i-1] == '=':
			quote = c
		}
	}
	return len(s)
}

// where office files keep their words
var office = map[string]*regexp.Regexp{
	".docx": regexp.MustCompile(`^word/(document|footnotes)\.xml$`),
	".pptx": regexp.MustCompile(`^ppt/(slides|notesSlides)/[^/]+\.xml$`),
	".xlsx": regexp.MustCompile(`^xl/sharedStrings\.xml$`),
}

// upTo cuts a text off without breaking a letter.
func upTo(text string, most int) string {
	if len(text) <= most {
		return text
	}
	for most > 0 && !utf8.RuneStart(text[most]) {
		most--
	}
	return text[:most]
}

// readable turns bytes into text, also from before everything was UTF-8.
func readable(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	out, _ := charmap.Windows1252.NewDecoder().Bytes(b)
	return string(out)
}

// TextOf is the words in a file, or nothing if it has none that this can read, and whether that is all of them. It gives
// at most `most` bytes, and reads and unpacks no more than what is left, however much a small file claims to hold.
func (s *Store) TextOf(space string, f File, most int, left *int) (text string, all bool) {
	if s.Words != nil {
		if text, ok := s.Words(space, f, min(most, max(*left, 0))); ok {
			*left -= len(text)
			return upTo(text, most), len(text) <= most
		}
	}
	s.reading.Lock() // one at a time, because many at once would need a lot of memory
	defer s.reading.Unlock()
	o, err := s.Object(space, f.Digest)
	if err != nil {
		return "", true
	}
	defer o.Close()
	all = true
	read := func(r io.Reader) string {
		b, _ := io.ReadAll(io.LimitReader(r, int64(max(*left, 0))+1))
		if len(b) > *left {
			b, all = b[:max(*left, 0)], false
			for i := 0; i < 3 && len(b) > 0 && !utf8.Valid(b); i++ { // the last letter may be cut in half
				if r, _ := utf8.DecodeLastRune(b); r != utf8.RuneError {
					break
				}
				b = b[:len(b)-1]
			}
		}
		*left -= len(b)
		return readable(b)
	}
	parts := office[strings.ToLower(path.Ext(f.Path))]
	switch {
	case parts != nil:
		if f.Size > maxOffice {
			return "", false
		}
		z, err := zip.NewReader(o, f.Size)
		if err != nil {
			return "", true
		}
		var out strings.Builder
		for _, part := range z.File {
			if !parts.MatchString(part.Name) {
				continue
			}
			if out.Len() >= most || *left <= 0 {
				all = false
				break
			}
			if r, err := part.Open(); err == nil {
				out.WriteString(plain(read(r)) + "\n")
				r.Close()
			}
		}
		text = out.String()
	case f.Type == "text/html":
		text = plain(read(o))
	case f.Type == "image/svg+xml" || strings.HasPrefix(f.Type, "text/") && f.Type != "text/css" && f.Type != "text/javascript" || f.Type == "application/json":
		text = read(o)
	}
	return upTo(text, most), all && len(text) <= most
}

// ranked turns ids into something a query can join.
func ranked(ids []string) string {
	b, _ := json.Marshal(ids)
	return string(b)
}
