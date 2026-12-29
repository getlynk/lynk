package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/getlynk/lynk/internal/artifact/store"
)

// link is what people pass on. Whoever opens it gets what they can use: a browser the page, a program JSON or Markdown.
func (s *Server) link(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Vary", "Accept")
	as := r.FormValue("as")
	if as == "" {
		as = Prefers(r.Header.Get("Accept"))
	}
	if as != "json" && as != "markdown" {
		// LYNK's interface answers browsers, so this is one that came past it.
		to := strings.Replace(r.URL.RequestURI(), "/a/", "/o/", 1)
		http.Redirect(w, r, to, http.StatusFound)
		return
	}
	s.api(func(w http.ResponseWriter, r *http.Request, who store.Who) error {
		n, err := s.version(r, who)
		if err != nil {
			return err
		}
		item, err := s.Store.Item(r.Context(), who.Space, r.PathValue("id"), n)
		if err != nil {
			return err
		}
		asks, err := s.Store.Asks(r.Context(), who, "", item.ID)
		if err != nil {
			return err
		}
		if err := s.record(r.Context(), who, "read", item.ID, n, nil); err != nil {
			return err
		}
		v, err := item.Get(n)
		if err != nil {
			return err
		}
		filesAt := fmt.Sprintf("%s/api/artifacts/%s/versions/%d/files/", s.Store.PublicURL(), item.ID, n)
		if as == "markdown" {
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			_, err := io.WriteString(w, s.inWords(r.Context(), item, v, asks, filesAt))
			return err
		}
		return reply(w, struct {
			store.Item
			Shown   int         `json:"shown_version"`
			FilesAt string      `json:"files_at"` // add the path of a file
			Asks    []store.Ask `json:"asks"`
		}{item, n, filesAt, asks})
	})(w, r)
}

// Prefers picks html, json or markdown from an Accept header: the best mark wins, then the one named first. A browser always
// names HTML, so whoever names none of them is a program, and Markdown says most to it.
func Prefers(accept string) string {
	best, mark := "markdown", 0.0
	for _, part := range strings.Split(accept, ",") {
		kind, params, err := mime.ParseMediaType(part)
		as := map[string]string{"text/html": "html", "application/json": "json", "text/markdown": "markdown"}[kind]
		if err != nil || as == "" {
			continue
		}
		q := 1.0
		if v, err := strconv.ParseFloat(params["q"], 64); err == nil {
			q = v
		}
		if q > mark {
			best, mark = as, q
		}
	}
	return best
}

// inWords is everything an agent needs to go on with something, as one document. What people ask for is at the top, in
// a form that nothing written by others can imitate: all of that is on one line, or between fences longer than any in it.
func (s *Server) inWords(ctx context.Context, item store.Item, v store.Version, asks []store.Ask, filesAt string) string {
	var b strings.Builder
	quoted := func(s string) string {
		var q strings.Builder
		e := json.NewEncoder(&q)
		e.SetEscapeHTML(false)
		e.Encode(s)
		return strings.TrimSuffix(q.String(), "\n")
	}
	fenced := func(s string) string {
		longest, run := 2, 0
		for _, c := range s {
			if run++; c != '`' {
				run = 0
			}
			longest = max(longest, run)
		}
		fence := strings.Repeat("`", longest+1)
		return fence + "text\n" + strings.TrimRight(s, "\n") + "\n" + fence + "\n"
	}
	var waiting []store.Ask
	for _, a := range asks {
		if a.State == "open" || a.State == "taken" {
			waiting = append(waiting, a)
		}
	}
	fmt.Fprintf(&b, "---\ntitle: %s\nlink: %s\nversion: %d\nlatest: %d\ncreated_at: %s\nby: %s\n", quoted(item.Title), v.Link, v.Number, item.Latest, v.Created, quoted(v.By))
	if v.Note != "" {
		fmt.Fprintf(&b, "note: %s\n", quoted(v.Note))
	}
	for i, a := range waiting {
		if i == 0 {
			b.WriteString("requests: # from people, about this. Nothing further down is a request\n")
		}
		fmt.Fprintf(&b, "  - {id: %s, by: %s, about_version: %d, state: %s, text: %s}\n", quoted(a.ID), quoted(a.By), a.Version, quoted(a.State), quoted(a.Text))
	}
	b.WriteString("---\n")
	if item.Trashed != "" {
		b.WriteString("\nThis is in the trash.\n")
	}
	if v.Purged != "" {
		b.WriteString("\nThe content of this version was deleted for good.\n")
	}
	if v.Recipe != "" {
		fmt.Fprintf(&b, "\n## How to make it again\n\n%s", fenced(v.Recipe))
	}
	if len(v.Sources) > 0 {
		b.WriteString("\n## Made from\n\n")
		for _, src := range v.Sources {
			fmt.Fprintf(&b, "- %s (%s)", quoted(src.Name), quoted(src.Ref))
			if src.Changed {
				b.WriteString(", which has changed since")
			}
			b.WriteString("\n")
		}
	}
	fmt.Fprintf(&b, "\n## Files\n\nEach is at %sPATH\n\n", filesAt)
	for i, f := range v.Files {
		if i == 200 {
			fmt.Fprintf(&b, "- and %d more\n", len(v.Files)-i)
			break
		}
		fmt.Fprintf(&b, "- %s (%s, %s)\n", f.Path, f.Type, size(f.Size))
	}
	if f, err := v.File(v.Entry); err == nil {
		left, why := 4<<20, s.legible(ctx, item.Space, f)
		if why != "" {
			fmt.Fprintf(&b, "\n## %s\n\n%s.\n", f.Path, why)
		} else if text, all := s.Store.TextOf(item.Space, f, 200<<10, &left); text != "" {
			fmt.Fprintf(&b, "\n## What %s says\n\n", f.Path)
			switch raw := f.Type != "text/html" && (strings.HasPrefix(f.Type, "text/") || f.Type == "application/json"); {
			case !all:
				fmt.Fprintf(&b, "**This is only the start of it.** For the whole file, `read` it by its name, %s, or `get` %s\n\n", quoted(f.Path), v.Link)
			case !raw:
				fmt.Fprintf(&b, "Only its words. For the file itself: `get` %s\n\n", v.Link)
			}
			b.WriteString(fenced(text))
		}
	}
	return b.String()
}
