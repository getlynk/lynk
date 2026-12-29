package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"html"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
)

// Keep the published URL of the third-party notices.
//
//go:embed NOTICE.md
var notices []byte

//go:embed view
var viewFiles embed.FS

// own are the scripts, styles and fonts of our pages, under an address that changes with them.
var own = sync.OnceValue(func() map[string][]byte {
	out := map[string][]byte{"README.md": notices}
	list, _ := viewFiles.ReadDir("view")
	for _, e := range list {
		b, _ := viewFiles.ReadFile("view/" + e.Name())
		if name, packed := strings.CutSuffix(e.Name(), ".gz"); packed {
			if z, err := gzip.NewReader(bytes.NewReader(b)); err == nil {
				b, _ = io.ReadAll(z)
				out[name] = b
			}
			continue
		}
		out[e.Name()] = b
	}
	return out
})

var ownAt = sync.OnceValue(func() string {
	h := sha256.New()
	for _, name := range []string{"view.css", "code.css", "pages.js", "table.js", "table.css", "diagram.js"} {
		h.Write(own()[name])
	}
	return "/c/-/" + hex.EncodeToString(h.Sum(nil)[:6]) + "/"
})

func (s *Server) asset(w http.ResponseWriter, r *http.Request, name string) {
	b, ok := own()[path.Base(name)]
	if !ok {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", map[string]string{".md": "text/plain", ".js": "text/javascript", ".css": "text/css", ".woff2": "font/woff2"}[path.Ext(name)]+map[bool]string{false: "; charset=utf-8"}[path.Ext(name) == ".woff2"])
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	h.Set("Access-Control-Allow-Origin", "*") // for the fonts, because our pages have no origin either
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	if path.Ext(name) == ".js" {
		h.Add("Vary", "Accept-Encoding")
	}
	if len(b) > 100<<10 && path.Ext(name) == ".js" && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		if packed, err := viewFiles.ReadFile("view/" + path.Base(name) + ".gz"); err == nil {
			h.Set("Content-Encoding", "gzip")
			b = packed
		}
	}
	s.send(w, http.StatusOK, b)
}

// viewPolicy lets a page of ours use the pictures that belong to it and our own styles, and scripts only if it starts with some.
func (s *Server) viewPolicy(pictures, start string) string {
	ours, scripts := s.contentURL()+"/c/-/", ""
	if strings.Contains(start, "<script defer src=/c/-/") {
		scripts = " " + ours
	}
	return "sandbox allow-scripts allow-popups allow-popups-to-escape-sandbox; default-src 'none'; " + onlyFrameScript + scripts + "; style-src 'unsafe-inline' " + ours +
		"; font-src " + ours + "; img-src data: " + pictures + "; form-action 'none'; base-uri 'none'"
}

// viewStart begins a page. What it needs comes from `own`.
func viewStart(title string, needs ...string) string {
	var b strings.Builder
	b.WriteString("<!doctype html><html lang=en><meta charset=utf-8><meta name=viewport content='width=device-width,initial-scale=1'><title>" + html.EscapeString(title) + "</title>")
	return b.String() + using(append([]string{"view.css", "code.css"}, needs...)...)
}

// using brings in some of our own styles and scripts.
func using(needs ...string) string {
	var b strings.Builder
	for _, n := range needs {
		if at := ownAt() + n; strings.HasSuffix(n, ".css") {
			b.WriteString("<link rel=stylesheet href=" + at + ">")
		} else {
			b.WriteString("<script defer src=" + at + "></script>")
		}
	}
	return b.String()
}

// diagrams are what it takes to draw those in a page, if there are any. Nothing else that is written there can look like one.
func diagrams(page []byte) []string {
	if bytes.Contains(page, []byte("<pre class=mermaid>")) {
		return []string{"mermaid.js", "diagram.js"}
	}
	return nil
}

// notice is a page with one sentence. With again, it comes back by itself.
func (s *Server) notice(w http.ResponseWriter, code int, text string, again bool) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", s.viewPolicy("'none'", ""))
	more := ""
	if again {
		more = "<meta http-equiv=refresh content=0>"
	}
	s.send(w, code, []byte(viewStart("")+more+"<p class='notice"+map[bool]string{true: " busy"}[again]+"' role=status>"+html.EscapeString(text)+"</p>"), []byte(frameScript))
}
