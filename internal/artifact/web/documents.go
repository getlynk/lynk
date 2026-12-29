package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/artifact/made"
	"github.com/getlynk/lynk/internal/artifact/store"
)

// Documents that no browser can show, or not well: Word, slides, sheets, PDF, notebooks, tables, archives and code. They
// become pages of our own. Some are drawn here from the file itself, and the rest from what the package made keeps: a
// program in a container turned it into pictures, cells and words. Either way it was written by others, so these pages
// come from the same address and in the same sandbox as published pages, and no script but ours runs in them.

type family int

const (
	other  family = iota
	paper         // pages and slides, made
	sheets        // made
	photo         // an image that browsers don't know, made
	media         // sound and film: browsers play them, only the still is made
	table         // CSV and TSV
	code
	data // JSON
	notebook
	diagram // Mermaid
	archive
	book
)

var families = func() map[string]family {
	out := map[string]family{}
	for f, names := range map[family]string{
		paper: "pdf docx docm dotx dotm doc dot odt ott fodt rtf pptx pptm ppsx ppsm potx potm ppt pps odp otp fodp odg vsdx", sheets: "xlsx xlsm xltx xltm xlsb xls ods ots fods sqlite sqlite3 db",
		photo: "heic heif tif tiff", media: "mp4 mov m4v webm mkv avi mp3 m4a wav flac ogg oga opus aac", table: "csv tsv", data: "json geojson jsonl ndjson", notebook: "ipynb", diagram: "mmd mermaid",
		archive: "zip tar tgz", book: "epub",
	} {
		for _, n := range strings.Fields(names) {
			out[n] = f
		}
	}
	for n := range languages {
		out[n] = code
	}
	return out
}()

func ending(name string) string {
	if n := strings.ToLower(path.Base(name)); n == "dockerfile" || n == "makefile" {
		return n
	} else if strings.HasSuffix(n, ".tar.gz") {
		return "tgz"
	}
	return strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
}

// familyOf goes by the name alone, like the type of a file. A page or a drawing stays what its type says.
func familyOf(f store.File) family {
	switch f.Type {
	case "text/html", "text/markdown", "image/svg+xml":
		return other
	}
	return families[ending(f.Path)]
}

func (f family) made() bool { return f == paper || f == sheets || f == photo || f == media }

// what is too much to draw here is shown as plain text
var most = map[family]int64{code: 512 << 10, data: 2 << 20, notebook: 40 << 20, diagram: 100 << 10, table: 100 << 20, archive: 5 << 30, book: 60 << 20}

func ofFile(space string, f store.File) made.Of {
	return made.Of{Space: space, Digest: f.Digest, Ext: ending(f.Path)}
}

var reasons = map[string]string{
	"password": "It needs a password to open",
	"broken":   "It is damaged, or not what its name says",
	"large":    "It is too large to show here",
	"empty":    "There is nothing in it",
}

// visible fills in how a document is shown, if browsers can't do that themselves.
func (s *Server) visible(st *stage, space string, f store.File) {
	k := familyOf(f)
	at, _, _ := strings.Cut(st.Src, "?")
	switch {
	case k == other:
		return
	case !k.made():
		if f.Size > most[k] {
			if st.How != "download" {
				st.How, st.Src = "text", at+"?as=text"
			}
			return
		}
		st.How, st.Src = "view", at+"?as=view"
		return
	case !s.Made.On() || f.Digest == "":
		if !s.Made.On() && k != media && st.How != "pdf" {
			st.Why = "The hub needs Docker and the document converter to show this file."
			st.How = "download"
			st.Src = ""
		}
		return
	}
	facts, ok := s.Made.Facts(ofFile(space, f))
	if ok && facts.Kind == "no" {
		if k == paper || k == sheets || k == photo {
			st.Why = reasons[facts.Why]
		}
		return
	}
	if !ok {
		st.Pending = true
		s.Made.Want(ofFile(space, f))
	}
	switch k {
	case paper:
		st.How, st.Src, st.Thumb = "view", at+"?as=view", at+"?as=picture"
	case sheets:
		st.How, st.Src = "view", at+"?as=view"
	case photo:
		st.How, st.Src = "image", at+"?as=picture"
	case media:
		st.Thumb = at + "?as=picture"
	}
}

// ahead has everything made visible that a new version brings, so that nobody has to wait for it.
func (s *Server) ahead(space string, files []store.File) {
	for i, f := range files {
		if i < 50 && familyOf(f).made() && s.Made.On() {
			s.Made.Want(ofFile(space, f))
		}
	}
}

// Begin connects this server with what makes documents visible, and catches up on what was published before.
func (s *Server) Begin(ctx context.Context, m *made.Maker) {
	s.Made = m
	s.Store.Words = func(space string, f store.File, room int) (string, bool) {
		return s.words(ctx, space, f, room)
	}
	m.Open, m.Full = s.Store.Object, s.Store.Full
	m.Done = func(of made.Of) {
		if err := s.Store.ReadAgain(of.Space, of.Digest); err != nil {
			slog.Error("the words of a document can't be found yet", "error", err)
		}
	}
	if m.On() {
		s.CatchUp(ctx)
	}
}

// CatchUp queues documents published while the converter was unavailable.
func (s *Server) CatchUp(ctx context.Context) {
	if !s.Made.On() {
		return
	}
	spaces, files, err := s.Store.Entries(ctx)
	if err != nil {
		slog.Error("older documents are made visible when someone opens them", "error", err)
	}
	for i, f := range files {
		s.ahead(spaces[i], []store.File{f})
	}
}

// drawn answers for a document as a page of ours, or for a part of one.
func (s *Server) drawn(w http.ResponseWriter, r *http.Request, as, space string, f store.File, pictures string) {
	k, h := familyOf(f), w.Header()
	of := ofFile(space, f)
	if k.made() {
		patience := 45 * time.Second
		if as == "view" && r.FormValue("wait") == "" {
			patience = 3 * time.Second // then it says so
		}
		ctx, stop := context.WithTimeout(r.Context(), patience)
		facts, err := s.Made.Wait(ctx, of)
		stop()
		switch {
		case errors.Is(err, context.DeadlineExceeded) && as == "view":
			s.notice(w, http.StatusServiceUnavailable, "Getting this ready", true)
			return
		case err != nil:
			s.notice(w, http.StatusServiceUnavailable, "This can’t be shown right now. You can still download it.", false)
			return
		case facts.Kind == "no":
			s.notice(w, http.StatusUnprocessableEntity, reasons[facts.Why]+".", false)
			return
		}
		if as != "view" {
			name := r.FormValue("part")
			if as == "picture" {
				name = map[string]string{"pages": "p1.webp", "slides": "p1.webp"}[facts.Kind]
				if name == "" {
					name = "picture.webp"
				}
			}
			p, err := s.Made.Part(of, name)
			if err != nil || !strings.HasSuffix(name, ".webp") {
				contentError(w, "There is no such picture.", http.StatusNotFound)
				return
			}
			defer p.Close()
			h.Set("Content-Type", "image/webp")
			h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
			http.ServeContent(w, r, "", time.Time{}, p)
			return
		}
	}
	if as != "view" || k == other || k == photo || k == media || !k.made() && f.Size > most[k] {
		contentError(w, "This can't be shown that way.", http.StatusNotFound)
		return
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	if k == table { // it may be long, so it isn't put together in memory
		s.tableFile(w, r, space, f, pictures)
		return
	}
	page, err := s.drawing(r.Context(), space, f)
	if err != nil {
		if r.Context().Err() == nil {
			slog.Warn("a document can't be drawn", "digest", f.Digest, "file", ending(f.Path), "error", err)
		}
		s.notice(w, http.StatusUnprocessableEntity, reasons["broken"]+".", false)
		return
	}
	h.Set("Content-Security-Policy", s.viewPolicy(pictures, page.start))
	s.send(w, http.StatusOK, []byte(inLight(r, page.start)), page.body, []byte(frameScript))
}

// drawing is a page of ours: how it starts, and what is in it.
type drawing struct {
	start string
	body  []byte
}

func (s *Server) drawing(ctx context.Context, space string, f store.File) (drawing, error) {
	key := "view/" + ending(f.Path) + "/" + f.Digest
	done, err := s.turn(ctx)
	if err != nil {
		return drawing{}, err
	}
	defer done()
	if d, ok := s.kept.get(key); ok {
		return d.(drawing), nil
	}
	d, err := s.draw(ctx, space, f)
	if err == nil {
		s.kept.put(key, d, len(d.body)+1000)
	}
	return d, err
}

func (s *Server) draw(ctx context.Context, space string, f store.File) (drawing, error) {
	k, title := familyOf(f), path.Base(f.Path)
	switch k {
	case paper:
		p, err := s.paper(space, f)
		if err != nil {
			return drawing{}, err
		}
		return drawPaper(title, p, nil), nil
	case sheets:
		b, err := s.Made.Read(ofFile(space, f), "made.json")
		return drawTable(title, b, nil), err
	}
	o, err := s.Store.Object(space, f.Digest)
	if err != nil {
		return drawing{}, err
	}
	defer o.Close()
	if k == archive { // only its list of names is read
		body, err := archivePage(ctx, f.Path, o)
		return drawing{viewStart(title), body}, err
	}
	b, err := io.ReadAll(o)
	if err != nil {
		return drawing{}, err
	}
	body, err := written(ctx, k, f.Path, b)
	return drawing{viewStart(title, diagrams(body)...), body}, err
}

// words are what a document says, for the search and for agents. Of what isn't made visible yet, there are none.
func (s *Server) words(ctx context.Context, space string, f store.File, room int) (string, bool) {
	k := familyOf(f)
	switch {
	case k == paper || k == sheets:
		if _, ok := s.Made.Facts(ofFile(space, f)); !ok {
			return "", false
		}
		o, err := s.Made.Part(ofFile(space, f), "text")
		if err != nil {
			return "", true
		}
		defer o.Close()
		b, _ := io.ReadAll(io.LimitReader(o, int64(room)+4))
		return string(bytes.ToValidUTF8(b, nil)), true
	case k == archive || (k == notebook || k == book) && f.Size <= 20<<20:
		o, err := s.Store.Object(space, f.Digest)
		if err != nil {
			return "", true
		}
		defer o.Close()
		text := ""
		if k == archive {
			text, _ = archiveText(ctx, f.Path, o)
		} else if b, err := io.ReadAll(o); err == nil {
			text, _ = saying(ctx, k, b)
		}
		return text[:min(len(text), room+4)], true
	}
	return "", false
}

// legible waits until the words of a document can be read, and says what is in the way if they never can.
func (s *Server) legible(ctx context.Context, space string, f store.File) string {
	if k := familyOf(f); k != paper && k != sheets || !s.Made.On() {
		return ""
	}
	ctx, stop := context.WithTimeout(ctx, 80*time.Second) // `lynk` waits for 90
	defer stop()
	if facts, err := s.Made.Wait(ctx, ofFile(space, f)); err == nil && facts.Kind == "no" {
		return reasons[facts.Why]
	} else if err != nil && !errors.Is(err, made.ErrNotNow) {
		return "It is still being read. Try again in a minute"
	}
	return ""
}

// text answers with what a file says, in Markdown where that helps: how an agent reads a document. It waits for one that is
// being made visible.
func (s *Server) text(w http.ResponseWriter, r *http.Request, who store.Who) error {
	n, err := s.version(r, who)
	if err != nil {
		return err
	}
	f, err := s.Store.FileOf(r.Context(), who.Space, r.PathValue("id"), n, r.PathValue("path"), true)
	if err != nil {
		return err
	}
	if err := s.record(r.Context(), who, "read", r.PathValue("id"), n, map[string]any{"digest": f.Digest}); err != nil {
		return err
	}
	if why := s.legible(r.Context(), who.Space, f); why != "" {
		return store.Bad(f.Path + " " + strings.TrimPrefix(why, "It "))
	}
	left := 64 << 20
	text, all := s.Store.TextOf(who.Space, f, 32<<20, &left)
	if text == "" {
		return store.Bad("there are no words in " + f.Path + " that can be read here")
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	if !all {
		text += "\n\n[This is only the start of it. The file has more.]\n"
	}
	s.send(w, http.StatusOK, []byte(text))
	return nil
}

var errNotReady = errors.New("This can’t be compared right now.")

// betweenDocuments compares two versions of one of these, by its words or cells, or by the text of what is written.
func (s *Server) betweenDocuments(ctx context.Context, item store.Item, old, v store.Version, was, f store.File) (d Difference, ok bool, err error) {
	k, title := familyOf(f), path.Base(f.Path)
	if k.made() {
		if k != paper && k != sheets || !s.Made.On() {
			return d, false, nil
		}
		for _, x := range []store.File{was, f} {
			facts, err := s.Made.Wait(ctx, ofFile(item.Space, x))
			if errors.Is(err, made.ErrNotNow) {
				return d, false, errNotReady
			} else if err != nil || facts.Kind == "no" {
				return d, false, err
			}
		}
	} else if max(was.Size, f.Size) > most[k] {
		return d, false, nil
	}
	done, err := s.turn(ctx)
	if err != nil {
		return d, false, err
	}
	defer done()
	key := fmt.Sprintf("%s/%d/%d/%s", item.ID, old.Number, v.Number, f.Path)
	if was, ok := s.kept.get(key); ok {
		return was.(Difference), true, nil
	}
	switch k {
	case paper:
		a, err := s.paper(item.Space, was)
		b, err2 := s.paper(item.Space, f)
		if err := errors.Join(err, err2); err != nil {
			return d, false, err
		}
		d = betweenPaper(title, a, b)
	case sheets, table:
		a, _, err := s.book(item.Space, was)
		b, raw, err2 := s.book(item.Space, f)
		if err != nil || err2 != nil {
			return d, false, nil
		}
		if d, ok = betweenBooks(title, raw, a, b); !ok {
			return d, false, nil
		}
	default:
		if d, err = s.betweenWritten(ctx, item.Space, title, was, f); err != nil {
			return Difference{}, false, nil
		}
	}
	s.kept.put(key, d, len(d.page)+100_000)
	return d, true, nil
}

func (s *Server) betweenWritten(ctx context.Context, space, title string, was, f store.File) (Difference, error) {
	k, both := familyOf(f), [2]*doc{}
	asText := k == code || k == data || k == diagram
	for i, x := range []store.File{was, f} {
		if asText {
			o, err := s.Store.Object(space, x.Digest)
			if err != nil {
				return Difference{}, err
			}
			b, err := io.ReadAll(o)
			o.Close()
			if err != nil {
				return Difference{}, err
			}
			if k == data {
				b = []byte(pretty(b))
			}
			both[i] = plainDoc(b)
			continue
		}
		page, err := s.draw(ctx, space, x)
		if err != nil {
			return Difference{}, err
		}
		both[i] = parse(page.body, func(string) string { return "" })
	}
	if a, b := both[0], both[1]; len(a.words)+len(b.words) > maxWords {
		return Difference{}, errors.New("too many words")
	}
	d := between(both[0], both[1])
	if d.page != nil {
		d.start = viewStart(title, diagrams(d.page)...)
		if asText {
			d.start, d.page = d.start+"<pre class=lines style='padding-left:20px'>", append(d.page, "</pre>"...)
		}
	}
	return d, nil
}
