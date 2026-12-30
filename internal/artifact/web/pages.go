package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/getlynk/lynk/internal/artifact/store"
)

// What people see is LYNK's interface, in ../../../web. The pages made here have nothing to press: the thing itself in a
// whole window (/o/), and in a chat (/e/). What others wrote passes through html/template, which makes it harmless.
//
//go:embed pages.html
var pagesHTML string

type parentsKey struct{}

func WithParents(r *http.Request, origins []string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), parentsKey{}, origins))
}

func (s *Server) page(layout string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name, data, code := layout, any(nil), http.StatusOK
		who, err := s.who(r)
		if err == nil {
			data, err = s.whole(r, who, name == "embed")
		}
		if err != nil {
			code = status(err)
			text := err.Error()
			switch code {
			case http.StatusNotFound:
				text = "There is nothing here, or you may not see it."
			case http.StatusInternalServerError:
				text = "Something went wrong here."
			}
			name, data = "message", text
		}
		parents := "'none'"
		if layout == "embed" {
			if origins, _ := r.Context().Value(parentsKey{}).([]string); len(origins) > 0 {
				parents = strings.Join(origins, " ")
				if fields, ok := data.(map[string]any); ok {
					fields["Parents"] = parents
				}
			}
		}
		host := s.contentURL()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin") // a published page that opens one of ours can't steer it
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data: "+host+"; media-src "+host+"; frame-src "+host+"; base-uri 'none'; form-action 'none'; script-src '"+embedHash+"'"+
			"; frame-ancestors "+parents)
		var page bytes.Buffer
		if err := pages.ExecuteTemplate(&page, name, data); err != nil {
			slog.Error("a page can't be made", "template", name, "error", err)
			page.Reset()
			code = http.StatusInternalServerError
			pages.ExecuteTemplate(&page, "message", "Something went wrong here.")
		}
		s.send(w, code, page.Bytes())
	}
}

// whole is what one address is about, to show all of it.
func (s *Server) whole(r *http.Request, who store.Who, inChat bool) (map[string]any, error) {
	item, v, err := s.shown(r, who)
	if err != nil {
		return nil, err
	}
	st, err := s.stage(item, v, r.FormValue("file"))
	if err != nil {
		return nil, err
	}
	data := map[string]any{"Item": item, "V": v, "S": st, "InChat": inChat}
	if inChat {
		// In a chat, a page that runs could take the keyboard and get what someone types into the chat. No sandbox stops
		// that, and a browser doesn't tell anyone (tried in Chromium 156). So pages don't run there.
		data["Moves"] = st.How == "page" && s.hasScript(item.Space, v, st.Name)
	}
	if who.ID == "" {
		return data, nil
	}
	if s.BeginWrite != nil {
		end, err := s.BeginWrite()
		if err != nil {
			return data, nil
		}
		defer end()
	}
	if !inChat && v.Number == item.Latest {
		if _, err := s.Store.Look(r.Context(), who, item.ID, v.Number); err != nil {
			return nil, err
		}
	}
	return data, s.Store.Record(r.Context(), who, "open", item.ID, v.Number, nil)
}

// shown finds what an address is about, or says why it can't be shown.
func (s *Server) shown(r *http.Request, who store.Who) (store.Item, store.Version, error) {
	n, err := s.version(r, who)
	if err != nil {
		return store.Item{}, store.Version{}, err
	}
	item, err := s.Store.Item(r.Context(), who.Space, r.PathValue("id"), n)
	if err != nil {
		return item, store.Version{}, err
	}
	v, err := item.Get(n)
	if err != nil {
		return item, v, err
	}
	if item.Trashed != "" {
		return item, v, gone("“" + item.Title + "” is in the trash since " + day(item.Trashed) + ". To bring it back: lynk artifact restore " + item.ID)
	}
	if v.Purged != "" {
		return item, v, gone("The content of this version was deleted for good on " + day(v.Purged) + ".")
	}
	return item, v, nil
}

// stage says how to show one file of a version, or the list of them.
type stage struct {
	Name     string `json:"file,omitempty"`
	How      string `json:"how"` // page, markdown, text, view (a page of ours, see documents.go), marked, image, beside, video, audio, pdf, download or list
	Src      string `json:"src,omitempty"`
	Download string `json:"download,omitempty"`
	Size     int64  `json:"size,omitempty"`
	Page     bool   `json:"runs,omitempty"`  // of a marked one: it is a page with its own scripts
	Was      string `json:"was,omitempty"`   // the picture in the other version
	Since    int    `json:"since,omitempty"` // and which one that is
	Why      string `json:"why,omitempty"`   // of a download: what is in the way of showing it
	Thumb    string `json:"thumb,omitempty"` // a picture that stands for it
	Pending  bool   `json:"pending,omitempty"`
}

func (s *Server) stage(item store.Item, v store.Version, name string) (stage, error) {
	if name == "" {
		name = v.Entry
	}
	if name == "" {
		return stage{How: "list"}, nil
	}
	f, err := v.File(name)
	if err != nil {
		return stage{}, err
	}
	st := stage{Name: name, How: how(f), Size: f.Size, Src: s.contentPath(item.Space, item.ID, v.Number) + escape(name), Download: "/api/artifacts/" + item.ID + "/versions/" + fmt.Sprint(v.Number) + "/files/" + escape(name) + "?download=1"}
	if s.Made.On() && previewed(f) {
		st.Thumb = st.Src + "?as=preview"
	}
	if st.How == "markdown" && f.Size > maxMarkdown {
		st.How = "text"
	}
	if st.How == "markdown" || st.How == "text" {
		st.Src += "?as=" + st.How
	}
	if st.How != "markdown" && st.How != "page" {
		s.visible(&st, item.Space, f)
	}
	return st, nil
}

// counterpart is what a file was in another version: the one with the same name, or the one that opens first in both.
func counterpart(old, v store.Version, f store.File) (store.File, bool) {
	was, err := old.File(f.Path)
	if err != nil && f.Path == v.Entry && old.Entry != "" {
		was, err = old.File(old.Entry)
	}
	return was, err == nil
}

// embedScript tells the page around the preview that it is there, because a frame that could not load looks the same,
// and which version is the newest now, even when the chat is old. "Loading" goes when all there is to see has come.
const embedScript = `addEventListener("load",()=>document.querySelector(".loading")?.remove());const d=document.currentScript.dataset;for(const origin of (d.parents||"").split(" "))if(origin)parent.postMessage({lynk:"shown",latest:+d.latest},origin)`

var embedHash = func() string {
	h := sha256.Sum256([]byte(embedScript))
	return "sha256-" + base64.StdEncoding.EncodeToString(h[:])
}()

// hasScript says whether a page is more than it looks like without its scripts.
func (s *Server) hasScript(space string, v store.Version, name string) bool {
	f, err := v.File(name)
	if err != nil {
		return false
	}
	o, err := s.Store.Object(space, f.Digest)
	if err != nil {
		return false
	}
	defer o.Close()
	b, _ := io.ReadAll(io.LimitReader(o, 5<<20))
	return bytes.Contains(bytes.ToLower(b), []byte("<script"))
}

// how says in which way a browser shows a file.
func how(f store.File) string {
	kind, _, _ := strings.Cut(f.Type, "/")
	switch {
	case f.Type == "text/html":
		return "page"
	case f.Type == "text/markdown":
		return "markdown"
	case f.Type == "application/pdf":
		return "pdf"
	case familyOf(f) == photo: // only Safari can
		return "download"
	case kind == "image" || kind == "video" || kind == "audio":
		return kind
	case kind == "text" || f.Type == "application/json" || f.Type == "application/xml":
		return "text"
	}
	return "download"
}

func escape(path string) string {
	parts := strings.Split(path, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

func size(n int64) string {
	return byteSize(float64(n))
}
func byteSize(f float64) string {
	units := []string{"bytes", "KB", "MB", "GB", "TB"}
	for len(units) > 1 && f >= 1000 {
		f, units = f/1000, units[1:]
	}
	if units[0] == "bytes" || f >= 100 {
		return fmt.Sprintf("%.0f %s", f, units[0])
	}
	return fmt.Sprintf("%.1f %s", f, units[0])
}

var pages = template.Must(template.New("").Funcs(template.FuncMap{"size": size, "shown": func() template.JS { return embedScript }}).Parse(pagesHTML))
