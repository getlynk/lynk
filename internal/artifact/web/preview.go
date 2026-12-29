package web

import (
	"archive/tar"
	"io"
	"net/http"

	"github.com/getlynk/lynk/internal/artifact/store"
)

func (s *Server) preview(w http.ResponseWriter, r *http.Request, space, id string, n int, f store.File) error {
	if !s.Made.On() || how(f) != "page" {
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
		images, e := s.Made.PreviewContext(r.Context(), func(w io.Writer) error {
			out := tar.NewWriter(w)
			for i, part := range append([]store.File{f}, v.Files...) {
				if part.Path == f.Path && i > 0 {
					continue
				}
				if e := out.WriteHeader(&tar.Header{Name: part.Path, Size: part.Size, Mode: 0600}); e != nil {
					return e
				}
				obj, e := s.Store.Object(space, part.Digest)
				if e != nil {
					return e
				}
				_, e = io.Copy(out, cancelReader{r.Context(), obj})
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
