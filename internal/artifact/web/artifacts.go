package web

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/getlynk/lynk/internal/artifact/store"
)

func (s *Server) lacking(w http.ResponseWriter, r *http.Request, who store.Who) error {
	var in struct {
		Digests []string `json:"digests"`
	}
	if err := read(w, r, &in); err != nil {
		return err
	}
	out, err := s.Store.Lacking(r.Context(), who.Space, in.Digests)
	if err != nil {
		return err
	}
	return reply(w, map[string]any{"lacking": out})
}

func (s *Server) publish(w http.ResponseWriter, r *http.Request, who store.Who) error {
	var d store.Draft
	if err := read(w, r, &d); err != nil {
		return err
	}
	item, unchanged, err := s.Store.Publish(r.Context(), who, r.PathValue("id"), d)
	if err != nil {
		return err
	}
	if v, err := item.Get(0); err == nil {
		s.ahead(who.Space, v.Files)
	}
	return reply(w, struct {
		store.Item
		Unchanged bool `json:"unchanged"`
	}{item, unchanged})
}

func number(r *http.Request, name string, otherwise, low, high int) (int, error) {
	v := r.FormValue(name)
	if v == "" {
		return otherwise, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < low || n > high {
		return 0, store.Bad(name + " is a number from " + strconv.Itoa(low) + " to " + strconv.Itoa(high))
	}
	return n, nil
}

func (s *Server) list(w http.ResponseWriter, r *http.Request, who store.Who) error {
	limit, err := number(r, "limit", 100, 1, 1000)
	offset, err2 := number(r, "offset", 0, 0, 1<<40)
	if err := errors.Join(err, err2); err != nil {
		return err
	}
	items, total, some, err := s.Store.Items(r.Context(), who.Space, store.Query{Find: r.FormValue("find"), Trashed: r.FormValue("trashed") == "1", Limit: limit, Offset: offset})
	if err != nil {
		return err
	}
	if r.FormValue("stage") == "" {
		return reply(w, map[string]any{"artifacts": items, "total": total, "only_some_words": some})
	}
	type staged struct {
		store.Item
		Stage stage `json:"stage"`
	}
	out := []staged{}
	for _, i := range items {
		f := store.File{Path: i.Entry, Type: i.Type, Size: i.Size}
		if familyOf(f) != other { // whether it is ready to be shown depends on what is in it
			if one, err := s.Store.FileOf(r.Context(), who.Space, i.ID, i.Latest, i.Entry, true); err == nil {
				f = one
			}
		}
		st, err := s.stage(i, store.Version{Number: i.Latest, Entry: i.Entry, Files: []store.File{f}}, "")
		if err != nil {
			return err
		}
		out = append(out, staged{i, st})
	}
	return reply(w, map[string]any{"artifacts": out, "total": total, "only_some_words": some})
}

func (s *Server) show(w http.ResponseWriter, r *http.Request, who store.Who) error {
	n, err := number(r, "version", 0, 0, 1<<53-1)
	if err != nil {
		return err
	}
	item, err := s.Store.Item(r.Context(), who.Space, r.PathValue("id"), n)
	if err != nil {
		return err
	}
	return reply(w, item)
}

// version reads {n} from the address: a number, or `latest`.
func (s *Server) version(r *http.Request, who store.Who) (int, error) {
	v := r.PathValue("n")
	if v == "" || v == "latest" {
		return s.Store.Latest(r.Context(), who.Space, r.PathValue("id"))
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, store.ErrNotFound
	}
	return n, nil
}

func (s *Server) file(w http.ResponseWriter, r *http.Request, who store.Who) error {
	n, err := s.version(r, who)
	if err != nil {
		return err
	}
	id := r.PathValue("id")
	f, err := s.Store.FileOf(r.Context(), who.Space, id, n, r.PathValue("path"), true)
	if err != nil {
		return err
	}
	if err := s.record(r.Context(), who, "read", id, n, map[string]any{"digest": f.Digest}); err != nil {
		return err
	}
	return s.object(w, r, who.Space, f.Digest, f.Type)
}

// object sends stored bytes to a program, or as a download to a browser. They never run in this place: pages do that
// under /c, in a sandbox.
func (s *Server) object(w http.ResponseWriter, r *http.Request, space, digest, kind string) error {
	f, err := s.Store.Object(space, digest)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", kind)
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("ETag", `"`+digest+`"`)
	h.Set("Content-Disposition", "attachment")
	http.ServeContent(w, r, "", st.ModTime(), f)
	return nil
}

func (s *Server) rename(w http.ResponseWriter, r *http.Request, who store.Who) error {
	var in struct {
		Title string `json:"title"`
	}
	if err := read(w, r, &in); err != nil {
		return err
	}
	return s.Store.Rename(r.Context(), who, r.PathValue("id"), in.Title)
}

func (s *Server) purge(w http.ResponseWriter, r *http.Request, who store.Who) error {
	var in struct {
		Version int  `json:"version"`
		All     bool `json:"all"`
	}
	if err := read(w, r, &in); err != nil {
		return err
	}
	if in.Version < 0 || (in.Version > 0) == in.All {
		return store.Bad("say which: a version, or all")
	}
	still, err := s.Store.Purge(r.Context(), who, r.PathValue("id"), in.Version)
	s.kept.forget()
	if err != nil {
		return err
	}
	return reply(w, map[string]any{"still_in": append([]string{}, still...)})
}

func (s *Server) events(w http.ResponseWriter, r *http.Request, who store.Who) error {
	after, err := number(r, "after", 0, 0, 1<<62)
	limit, err2 := number(r, "limit", 1000, 1, 1000)
	if err := errors.Join(err, err2); err != nil {
		return err
	}
	list, err := s.Store.Events(r.Context(), who, r.FormValue("item"), int64(after), limit)
	if err != nil {
		return err
	}
	return reply(w, map[string]any{"events": list, "more": len(list) == limit})
}

func (s *Server) ask(w http.ResponseWriter, r *http.Request, who store.Who) error {
	var in struct {
		Text    string `json:"text"`
		Version int    `json:"version"`
		Update  bool   `json:"update"` // instead of a text: what it was made from has changed
	}
	if err := read(w, r, &in); err != nil {
		return err
	}
	if in.Update {
		in.Text = makeAgain
	}
	id, err := s.Store.Ask(r.Context(), who, r.PathValue("id"), in.Version, in.Text)
	if err != nil {
		return err
	}
	return reply(w, map[string]any{"id": id})
}

// asks lists them. With wait=SECONDS it answers as soon as there is one, so a program hears about it at once.
func (s *Server) asks(w http.ResponseWriter, r *http.Request, who store.Who) error {
	wait, err := number(r, "wait", 0, 0, 60)
	if err != nil {
		return err
	}
	for until := time.Now().Add(time.Duration(wait) * time.Second); ; {
		list, err := s.Store.Asks(r.Context(), who, r.FormValue("state"), r.FormValue("item"))
		if err != nil {
			return err
		}
		if len(list) > 0 || time.Now().After(until) {
			return reply(w, map[string]any{"asks": list})
		}
		select {
		case <-r.Context().Done():
			return r.Context().Err()
		case <-time.After(time.Second):
		}
	}
}

func (s *Server) setAsk(w http.ResponseWriter, r *http.Request, who store.Who) error {
	var in struct {
		State  string `json:"state"`
		Place  string `json:"place"`
		Answer string `json:"answer"`
	}
	if err := read(w, r, &in); err != nil {
		return err
	}
	return s.Store.SetAsk(r.Context(), who, r.PathValue("id"), in.State, in.Place, in.Answer)
}
