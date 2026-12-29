package web

import (
	"archive/tar"
	"context"
	"html"
	"io"
	"net/http"
	"path"
	"strings"

	"github.com/getlynk/lynk/internal/artifact/store"
)

// previewed says whether a card shows this file as a picture that is made here. Documents that a package makes visible have their own.
func previewed(f store.File) bool {
	k, h := familyOf(f), how(f)
	return h == "page" || h == "markdown" || h == "text" && (k == other || k == table) || k != other && k != table && !k.made() && f.Size <= most[k]
}

// flat is a text, a table or a drawing of ours as one page for its picture, with the styles and scripts it needs. Much more than
// what the picture shows would only cost time.
func (s *Server) flat(ctx context.Context, space string, f store.File) (page []byte, err error) {
	if k := familyOf(f); k != other && k != table {
		d, err := s.drawing(ctx, space, f)
		return append([]byte(light(d.start)), d.body...), err
	}
	o, err := s.Store.Object(space, f.Digest)
	if err != nil {
		return nil, err
	}
	defer o.Close()
	text, err := io.ReadAll(io.LimitReader(o, maxMarkdown))
	if err != nil {
		return nil, err
	}
	if how(f) == "markdown" && f.Size <= maxMarkdown {
		if body, err := s.document(ctx, f.Digest, text); err != nil || body != nil {
			return append([]byte(light(markdownStart+using(append([]string{"code.css"}, diagrams(body)...)...))), body...), err
		}
	}
	text = decoded(text)
	return []byte(light(textStart) + html.EscapeString(strings.ToValidUTF8(string(text[:min(len(text), 20_000)]), ""))), nil
}

func (s *Server) preview(w http.ResponseWriter, r *http.Request, space, id string, n int, f store.File) error {
	if !s.Made.On() || !previewed(f) {
		return store.ErrNotFound
	}

	item, e := s.Store.Item(r.Context(), space, id, n)
	if e != nil {
		return e
	}
	v, e := item.Get(n)
	if e != nil {
		return e
	}
	if v.Size > 100<<20 {
		return store.ErrFull
	}
	key := "preview/" + v.Digest + "/" + f.Path
	found, ok := s.kept.get(key)
	if !ok {
		var page []byte
		if how(f) != "page" {
			if page, e = s.flat(r.Context(), space, f); e != nil {
				return e
			}
		}
		images, e := s.Made.PreviewContext(r.Context(), func(w io.Writer) error {
			out := tar.NewWriter(w)
			add := func(name string, size int64, from io.Reader) error {
				if e := out.WriteHeader(&tar.Header{Name: name, Size: size, Mode: 0600}); e != nil {
					return e
				}
				_, e := io.Copy(out, cancelReader{r.Context(), from})
				return e
			}
			files := v.Files
			if page == nil {
				files = append([]store.File{f}, files...)
			} else {
				// The first one is what is shown. Next to the file, so that its pictures are found.
				if e := add(path.Join(path.Dir(f.Path), ".lynk-preview.html"), int64(len(page)), strings.NewReader(string(page))); e != nil {
					return e
				}
				for name, b := range own() {
					if strings.Contains(string(page), ownAt()+name) || strings.HasSuffix(name, ".woff2") {
						if e := add(strings.TrimPrefix(ownAt(), "/")+name, int64(len(b)), strings.NewReader(string(b))); e != nil {
							return e
						}
					}
				}
			}
			for i, part := range files {
				if part.Path == f.Path && (i > 0 || page != nil) {
					continue
				}
				obj, e := s.Store.Object(space, part.Digest)
				if e != nil {
					return e
				}
				e = add(part.Path, part.Size, obj)
				obj.Close()
				if e != nil {
					return e
				}
			}
			return out.Close()
		})
		if e != nil {
			return e
		}
		size := 0
		for _, b := range images {
			size += len(b)
		}
		s.kept.put(key, images, size)
		found = images
	}
	kind := r.FormValue("size")
	if kind == "" {
		kind = "picture"
	}
	b := found.(map[string][]byte)[kind]
	if len(b) == 0 {
		return store.ErrNotFound
	}
	w.Header().Set("Content-Type", "image/webp")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	s.send(w, 200, b)
	return nil
}
