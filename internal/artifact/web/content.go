package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/util"
	"golang.org/x/text/encoding/charmap"
)

// Published pages are code written by an agent, perhaps after reading something hostile. They run in a browser that is
// signed in to this server and sits inside someone's private network. So:
//
//   - They run in a sandbox without an origin: no cookies, no storage, no reading of other pages here.
//   - They load only their own files and the well-known script hosts below. They can still send out what they contain and
//     what is typed into them: through WebRTC, which browsers don't stop, or a link that someone follows.
//   - Their files are under an address signed for one version and a few hours. That address is all a page can use,
//     because a sandboxed page can't prove who is looking.
//   - They may be shown in a frame anywhere, such as in a chat: whoever knows such an address can read the file anyway.
const cdns = "https://cdn.jsdelivr.net https://unpkg.com https://cdnjs.cloudflare.com https://esm.sh https://cdn.tailwindcss.com https://fonts.googleapis.com https://fonts.gstatic.com"

// Turning a document into a page takes a hundred times its size in memory. Longer ones are shown as text.
const maxMarkdown = 512 << 10

// In a table every row gets as many cells as the first, so a small file can ask for millions.
const maxCells = 200_000

// cells is how many the tables in a document could have at most.
func cells(text []byte) (all int) {
	lines, widest := 0, 0
	for line := range bytes.Lines(append(text[:len(text):len(text)], '\n', '\n')) {
		if len(bytes.TrimSpace(line)) > 0 {
			lines, widest = lines+1, max(widest, bytes.Count(line, []byte("|")))
			continue
		}
		all, lines, widest = all+lines*widest, 0, 0
	}
	return all
}

// For every star or bracket, the renderer looks at those before it in the same paragraph. In half a megabyte of them, that takes
// minutes. This allows 15,000 stars or 5,000 brackets without an empty line between them, which takes a second at most.
const maxTangle = 250_000_000

func tangle(text []byte) (all int) {
	stars, brackets := 0, 0
	for line := range bytes.Lines(append(text[:len(text):len(text)], '\n', '\n')) {
		if len(bytes.TrimSpace(line)) > 0 {
			stars += bytes.Count(line, []byte("*")) + bytes.Count(line, []byte("_")) + bytes.Count(line, []byte("~"))
			brackets += bytes.Count(line, []byte("["))
			continue
		}
		all, stars, brackets = all+stars*stars+10*brackets*brackets, 0, 0
	}
	return all
}

func contentError(w http.ResponseWriter, msg string, code int) {
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, msg, code)
}

func decoded(b []byte) []byte {
	if utf8.Valid(b) {
		return bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	}
	if !bytes.HasPrefix(b, []byte("\xff\xfe")) && !bytes.HasPrefix(b, []byte("\xfe\xff")) {
		text, _ := charmap.Windows1252.NewDecoder().Bytes(b)
		return text
	}
	text, _ := io.ReadAll(textual(bytes.NewReader(b)))
	return bytes.ToValidUTF8(text, []byte("\uFFFD"))
}

// rendered turns a document into HTML, or nothing if that would be too much. Raw HTML in it is left out.
func rendered(text []byte) ([]byte, error) {
	if len(text) > maxMarkdown {
		return nil, nil
	}
	text = decoded(text)
	if len(text) > maxMarkdown || cells(text) > maxCells || tangle(text) > maxTangle {
		return nil, nil
	}
	var out bytes.Buffer
	err := markdown.Convert(text, &out)
	return out.Bytes(), err
}

const markdownStart = "<!doctype html><html lang=en><meta charset=utf-8><meta name=viewport content='width=device-width'><base target=_blank><style>" + markdownStyle + "</style><article>"

const textStart = `<!doctype html><meta charset=utf-8><meta name=viewport content="width=device-width"><style>:root{color-scheme:light dark}body{margin:0}pre{margin:0;padding:1rem;font:13px/1.55 ui-monospace,monospace;white-space:pre-wrap;overflow-wrap:anywhere}</style><pre>`

const window = 12 * time.Hour

func (s *Server) sign(payload string) string {
	m := hmac.New(sha256.New, s.key[:])
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:18])
}

// contentPath is where the files of one version are for now. It stays the same for hours, so browsers can keep them.
// With another version in `since`, that address can also mark what changed since then.
func (s *Server) contentPath(space, id string, n int, since ...int) string {
	until := time.Now().Add(2 * window).Truncate(window).Unix()
	payload := fmt.Sprintf("%s.%s.%d.%d", space, id, n, until)
	for _, v := range since {
		payload += fmt.Sprintf(".%d", v)
	}
	return s.contentURL() + "/c/" + payload + "." + s.sign(payload) + "/"
}

// contentURL is the address that published files are under. In front of LYNK it is not the one with the buttons, so that a
// page which gets out of its sandbox still can't press them.
func (s *Server) contentURL() string {
	if s.ContentURL != "" {
		return s.ContentURL
	}
	return s.Store.PublicURL()
}

func (s *Server) content(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if token == "-" { // the scripts and styles of our own pages
		s.asset(w, r, r.PathValue("path"))
		return
	}
	cut := strings.LastIndexByte(token, '.')
	parts := strings.Split(token, ".")
	if cut < 0 || len(parts) < 5 || len(parts) > 6 || !hmac.Equal([]byte(token[cut+1:]), []byte(s.sign(token[:cut]))) {
		contentError(w, "This address has expired. Open the artifact again.", http.StatusNotFound)
		return
	}
	if until, _ := strconv.ParseInt(parts[3], 10, 64); time.Now().Unix() > until {
		contentError(w, "This address has expired. Open the artifact again.", http.StatusGone)
		return
	}
	n, _ := strconv.Atoi(parts[2])
	name := r.PathValue("path")
	f, err := s.Store.FileOf(r.Context(), parts[0], parts[1], n, name, false)
	if err == store.ErrNotFound && (name == "" || strings.HasSuffix(name, "/")) {
		f, err = s.Store.FileOf(r.Context(), parts[0], parts[1], n, name+"index.html", false)
	}
	if err != nil {
		contentError(w, "There is no such file in this version.", http.StatusNotFound)
		return
	}
	o, err := s.Store.Object(parts[0], f.Digest)
	if err != nil {
		contentError(w, "This file can't be read.", http.StatusInternalServerError)
		return
	}
	defer o.Close()
	st, err := o.Stat()
	if err != nil {
		contentError(w, "This file can't be read.", http.StatusInternalServerError)
		return
	}

	own := s.contentURL() + "/c/" + token + "/"
	h := w.Header()
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "private, max-age=43200, immutable")
	h.Set("Access-Control-Allow-Origin", "*") // a page without an origin needs it for its own scripts, fonts and data
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	policy := "sandbox allow-scripts allow-forms allow-modals allow-popups allow-popups-to-escape-sandbox allow-downloads; default-src 'none'; " +
		"script-src 'unsafe-inline' 'unsafe-eval' 'wasm-unsafe-eval' blob: " + own + " " + cdns + "; style-src 'unsafe-inline' " + own + " " + cdns +
		"; img-src data: blob: " + own + "; media-src data: blob: " + own + "; font-src data: " + own + " " + cdns + "; connect-src data: blob: " + own + " " + cdns +
		"; webrtc 'block'; worker-src blob:; frame-src data: blob: " + own + "; form-action 'none'; base-uri " + own

	switch as := r.FormValue("as"); {
	case as == "preview":
		if err := s.preview(w, r, parts[0], parts[1], n, f); err != nil {
			contentError(w, "No preview available.", 404)
		}
		return
	case as == "marked" && len(parts) == 6:
		since, _ := strconv.Atoi(parts[4])
		page, err := s.marked(r.Context(), parts[0], parts[1], since, n, f)
		if err != nil {
			contentError(w, "What changed in this can't be shown.", http.StatusNotFound)
			return
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		if familyOf(f) != other || how(f) == "markdown" {
			policy = s.viewPolicy(own, string(page[0]))
		} else if how(f) != "page" {
			policy = quiet(policy)
		}
		h.Set("Content-Security-Policy", policy)
		if how(f) != "page" {
			page[0] = []byte(inLight(r, string(page[0])))
		}
		s.send(w, http.StatusOK, append(page, []byte(frameScript))...)
		return
	case as == "view" || as == "part" || as == "picture":
		s.drawn(w, r, as, parts[0], f, own)
		return
	case as == "markdown" && f.Size <= maxMarkdown:
		text, err := io.ReadAll(o)
		if err != nil {
			contentError(w, "This file can't be read.", http.StatusInternalServerError)
			return
		}
		page, err := s.document(r.Context(), f.Digest, text)
		if err != nil {
			contentError(w, "This file can't be shown.", http.StatusInternalServerError)
			return
		}
		if page == nil {
			h.Set("Content-Type", "text/plain; charset=utf-8")
			h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
			s.send(w, http.StatusOK, text)
			return
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		start := markdownStart + using(append([]string{"code.css"}, diagrams(page)...)...)
		h.Set("Content-Security-Policy", s.viewPolicy(own, start))
		s.send(w, http.StatusOK, []byte(inLight(r, start)), page, []byte(frameScript))
		return
	case as == "text":
		h.Set("Content-Type", "text/plain; charset=utf-8")
		h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	case f.Type == "text/html":
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", policy)
		if _, err := io.Copy(w, o); err == nil {
			io.WriteString(w, linkScript+frameScript)
		}
		return
	case f.Type == "application/pdf":
		// Browsers don't show a PDF in a sandbox. Its viewer is separate from this server either way.
		h.Set("Content-Type", f.Type)
		h.Set("Content-Security-Policy", "default-src 'none'")
	default:
		t := f.Type
		if strings.HasPrefix(t, "text/") || t == "application/json" {
			t += "; charset=utf-8"
		}
		h.Set("Content-Type", t)
		h.Set("Content-Security-Policy", policy)
	}
	http.ServeContent(w, r, "", st.ModTime(), o)
}

// inFrame tells LYNK how far down the reader is, so that the same place shows when marks come and go or another version is
// chosen, and passes Escape on. LYNK believes none of it more than that.
const inFrame = `(function(){var p=parent,d=document.documentElement,t=0;if(p===window)return;` +
	`addEventListener("message",function(e){if(e.source===p&&e.data&&typeof e.data.lynkTo==="number")scrollTo(0,e.data.lynkTo*d.scrollHeight)});` +
	`addEventListener("scroll",function(){t=t||setTimeout(function(){t=0;p.postMessage({lynkAt:scrollY/d.scrollHeight},"*")},60)},{passive:true});` +
	`addEventListener("keydown",function(e){if(e.key==="Escape"&&!e.defaultPrevented)p.postMessage({lynkKey:"Escape"},"*")})})()`

var frameScript = "<script>" + inFrame + "</script>"

// onlyFrameScript lets nothing else run in what was made from a document or a text.
var onlyFrameScript = func() string {
	h := sha256.Sum256([]byte(inFrame))
	return "script-src 'sha256-" + base64.StdEncoding.EncodeToString(h[:]) + "'"
}()

// quiet is the policy of a page without scripts of its own.
func quiet(policy string) string {
	from := strings.Index(policy, "script-src ")
	return policy[:from] + onlyFrameScript + policy[from+strings.Index(policy[from:], ";"):]
}

// The frame around a page may only show the page itself, so links that lead away open next to it.
const linkScript = `<script>addEventListener("click",function(e){var a=e.target.closest&&e.target.closest("a[href]");` +
	`if(a&&/^https?:$/.test(a.protocol)&&a.href.split("/").slice(0,5).join("/")!==location.href.split("/").slice(0,5).join("/")){a.target="_blank";a.rel="noopener"}},true)</script>`

// inLight is for a page that is light itself, such as LYNK, whatever the reader's device prefers.
func inLight(r *http.Request, start string) string {
	if r.FormValue("light") == "" {
		return start
	}
	return light(start)
}

func light(start string) string {
	return strings.NewReplacer("@media(prefers-color-scheme:dark)", "@media not all", "color-scheme:light dark", "color-scheme:light", "<html lang=en>", "<html lang=en data-light>").Replace(start)
}

var markdown = goldmark.New(goldmark.WithExtensions(extension.GFM, extension.Footnote), goldmark.WithRendererOptions(renderer.WithNodeRenderers(util.Prioritized(inFences{}, 100))))

const markdownStyle = `:root{color-scheme:light dark}body{margin:0;font:16px/1.6 system-ui,sans-serif;color:#1a1a1a;background:#fff}article{max-width:46rem;margin:0 auto;padding:1.5rem 1.25rem 4rem;overflow-wrap:break-word}
h1,h2,h3{line-height:1.25}pre{overflow:auto;padding:.75rem .9rem;background:#f4f4f4;border-radius:8px;font:13.5px/1.55 ui-monospace,monospace}pre.mermaid[data-processed]{background:none;padding:0;text-align:center}code{font:.9em ui-monospace,monospace}pre code{font:inherit}table{border-collapse:collapse;display:block;overflow:auto}
td,th{border:1px solid #ccc;padding:.35rem .6rem;text-align:left;vertical-align:top}blockquote{margin:0;padding-left:1rem;border-left:3px solid #ccc}img{max-width:100%}
@media(prefers-color-scheme:dark){body{color:#e6e6e6;background:#161616}pre{background:#222}td,th,blockquote{border-color:#444}a{color:#8ab4ff}}`

// difference compares a file with what it was in another version. It says no if this kind can't be compared.
func (s *Server) difference(ctx context.Context, item store.Item, old, v store.Version, was, f store.File) (d Difference, ok bool, err error) {
	if k := familyOf(f); k != other && k == familyOf(was) {
		return s.betweenDocuments(ctx, item, old, v, was, f)
	}
	kind := how(f)
	if kind != how(was) || kind != "page" && kind != "markdown" && kind != "text" || max(was.Size, f.Size) > maxMarked {
		return d, false, nil
	}
	done, err := s.turn(ctx) // like turning a document into a page, this takes many times its size
	if err != nil {
		return d, false, err
	}
	defer done()
	key := fmt.Sprintf("%s/%d/%d/%s", item.ID, old.Number, v.Number, f.Path) // which files they are never changes
	if was, ok := s.kept.get(key); ok {
		return was.(Difference), true, nil
	}
	read := func(in store.Version, f store.File) (*doc, error) {
		o, err := s.Store.Object(item.Space, f.Digest)
		if err != nil {
			return nil, err
		}
		defer o.Close()
		b, err := io.ReadAll(o)
		if err != nil || kind == "text" {
			return plainDoc(b), err
		}
		if kind == "markdown" {
			if b, err = rendered(b); b == nil {
				return nil, err
			}
		}
		return parse(b, func(src string) string {
			u, err := url.Parse(src)
			if err != nil || u.IsAbs() || u.Host != "" || u.Path == "" {
				return ""
			}
			picture, _ := in.File(path.Join(path.Dir(f.Path), u.Path))
			return picture.Digest
		}), nil
	}
	a, err := read(old, was)
	if err != nil {
		return d, false, err
	}
	b, err := read(v, f)
	if a == nil || b == nil || err != nil || max(len(a.words)+len(b.words), len(a.code)+len(b.code)) > maxWords {
		return d, false, err
	}
	d = between(a, b)
	s.kept.put(key, d, len(d.page)+100_000)
	return d, true, nil
}

// marked is a file of version n as a page, with marks where it changed since another version.
func (s *Server) marked(ctx context.Context, space, id string, since, n int, f store.File) ([][]byte, error) {
	before, err := s.Store.Item(ctx, space, id, since)
	if err != nil {
		return nil, err
	}
	item, err := s.Store.Item(ctx, space, id, n)
	if err != nil {
		return nil, err
	}
	old, err := before.Get(since)
	if err != nil {
		return nil, err
	}
	v, err := item.Get(n)
	if err != nil {
		return nil, err
	}
	was, ok := counterpart(old, v, f)
	if !ok {
		return nil, store.ErrNotFound
	}
	d, ok, err := s.difference(ctx, item, old, v, was, f)
	if err != nil {
		return nil, err
	}
	if !ok || d.page == nil {
		return nil, store.ErrNotFound
	}
	if d.start != "" {
		return [][]byte{[]byte(d.start), d.page, []byte(markStyle)}, nil
	}
	switch how(f) {
	case "page":
		return [][]byte{d.page, []byte(markStyle), []byte(linkScript)}, nil
	case "markdown":
		return [][]byte{[]byte(markdownStart + using(append([]string{"code.css"}, diagrams(d.page)...)...)), d.page, []byte(markStyle)}, nil
	}
	return [][]byte{[]byte(textStart), d.page, []byte("</pre>"), []byte(markStyle)}, nil
}
