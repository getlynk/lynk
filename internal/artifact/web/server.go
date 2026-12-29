// Package web is the HTTP side of what is published: the API under /api, for programs and for LYNK's interface, and the content itself.
package web

import (
	"crypto/rand"
	"net/http"
	"sync/atomic"

	"github.com/getlynk/lynk/internal/artifact/made"
	"github.com/getlynk/lynk/internal/artifact/store"
)

type Server struct {
	Store      *store.Store
	BeginWrite func() (func(), error)
	Space      string
	ContentURL string // where published files are, if not at the public address
	MaxObject  int64  // largest single file, in bytes
	Version    string // of this program
	key        [32]byte
	render     chan struct{} // held by the one document that is worked on: that takes a hundred times its size
	sending    atomic.Int64  // bytes made in memory that are on their way
	kept       kept
	Made       *made.Maker // makes documents visible; see documents.go
}

func New(s *store.Store) *Server {
	w := &Server{Store: s, MaxObject: 5 << 30, Version: "dev", render: make(chan struct{}, 1)}
	rand.Read(w.key[:]) // new at every start: signed content addresses only live for hours anyway
	return w
}

type handler func(w http.ResponseWriter, r *http.Request, who store.Who) error

func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/status", s.api(s.status))

	m.HandleFunc("POST /api/objects/lacking", s.api(s.lacking))
	m.HandleFunc("PUT /api/objects/{digest}", s.api(func(w http.ResponseWriter, r *http.Request, who store.Who) error {
		return s.Store.Put(r.Context(), who.Space, r.PathValue("digest"), http.MaxBytesReader(w, r.Body, s.MaxObject))
	}))

	m.HandleFunc("GET /api/artifacts", s.api(s.list))
	m.HandleFunc("POST /api/artifacts", s.api(s.publish))
	m.HandleFunc("GET /api/artifacts/{id}", s.api(s.show))
	m.HandleFunc("POST /api/artifacts/{id}/versions", s.api(s.publish))
	m.HandleFunc("GET /api/artifacts/{id}/versions/{n}/files/{path...}", s.api(s.file))
	m.HandleFunc("GET /api/artifacts/{id}/versions/{n}/text/{path...}", s.api(s.text))
	m.HandleFunc("PATCH /api/artifacts/{id}", s.api(s.rename))
	m.HandleFunc("DELETE /api/artifacts/{id}", s.api(func(w http.ResponseWriter, r *http.Request, who store.Who) error {
		return s.Store.Trash(r.Context(), who, r.PathValue("id"))
	}))
	m.HandleFunc("POST /api/artifacts/{id}/restore", s.api(func(w http.ResponseWriter, r *http.Request, who store.Who) error {
		return s.Store.Restore(r.Context(), who, r.PathValue("id"))
	}))
	m.HandleFunc("POST /api/artifacts/{id}/expiry", s.api(func(w http.ResponseWriter, r *http.Request, who store.Who) error {

		var in struct {
			Expires string
			Keep    bool
		}
		if err := read(w, r, &in); err != nil {
			return err
		}
		return s.Store.SetExpiry(r.Context(), who, r.PathValue("id"), in.Expires, in.Keep)
	}))
	m.HandleFunc("POST /api/artifacts/{id}/delete", s.api(func(w http.ResponseWriter, r *http.Request, who store.Who) error {

		var in struct{ Revision int }
		if err := read(w, r, &in); err != nil {
			return err
		}
		_, err := s.Store.DeleteTrash(r.Context(), who, r.PathValue("id"), in.Revision)
		s.kept.forget()
		return err
	}))
	m.HandleFunc("POST /api/artifacts/{id}/purge", s.api(s.purge))
	m.HandleFunc("GET /api/events", s.api(s.events))

	m.HandleFunc("POST /api/artifacts/{id}/asks", s.api(s.ask))
	m.HandleFunc("GET /api/asks", s.api(s.asks))
	m.HandleFunc("PATCH /api/asks/{id}", s.api(s.setAsk))
	m.HandleFunc("GET /api/sources", s.api(func(w http.ResponseWriter, r *http.Request, who store.Who) error {
		list, err := s.Store.Watched(r.Context(), who, r.FormValue("kind"))
		if err != nil {
			return err
		}
		return reply(w, map[string]any{"sources": list})
	}))
	m.HandleFunc("PUT /api/sources", s.api(func(w http.ResponseWriter, r *http.Request, who store.Who) error {
		var in store.Source
		if err := read(w, r, &in); err != nil {
			return err
		}
		return s.Store.Seen(r.Context(), who, in)
	}))

	m.HandleFunc("GET /api/accesses", s.api(s.accesses))
	// For LYNK's interface.
	m.HandleFunc("GET /api/waiting", s.api(s.waiting))
	m.HandleFunc("POST /api/seen", s.api(func(w http.ResponseWriter, r *http.Request, who store.Who) error {
		return s.Store.SeeAll(r.Context(), who)
	}))
	m.HandleFunc("GET /api/now", s.api(func(w http.ResponseWriter, r *http.Request, who store.Who) error {
		n, err := s.Store.Now(r.Context(), who.Space)
		if err != nil {
			return err
		}
		return reply(w, map[string]any{"now": n})
	}))
	m.HandleFunc("GET /api/artifacts/{id}/view", s.api(s.view))
	m.HandleFunc("GET /api/artifacts/{id}/versions/{n}/view", s.api(s.view))
	m.HandleFunc("GET /api/artifacts/{id}/versions/{n}/changes", s.api(s.changes))
	m.HandleFunc("POST /api/artifacts/{id}/back", s.api(s.back))
	m.HandleFunc("POST /api/asks/{id}/again", s.api(func(w http.ResponseWriter, r *http.Request, who store.Who) error {
		return s.Store.SetAsk(r.Context(), who, r.PathValue("id"), "open", "", "")
	}))

	m.HandleFunc("GET /a/{id}", s.link)
	m.HandleFunc("GET /a/{id}/v/{n}", s.link)
	m.HandleFunc("GET /o/{id}", s.page("open"))
	m.HandleFunc("GET /o/{id}/v/{n}", s.page("open"))
	m.HandleFunc("GET /e/{id}", s.page("embed"))
	m.HandleFunc("GET /e/{id}/v/{n}", s.page("embed"))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin") // with less, a browser doesn't say that our own form is ours
		h.Set("Cache-Control", "no-store")
		if foreign(r) {
			http.Error(w, "This only answers its own pages.", http.StatusForbidden)
			return
		}
		m.ServeHTTP(w, r)
	})
}

// Content has no path to the controls, even after URL normalization.
func (s *Server) Content() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /c/{token}/{path...}", s.content)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		m.ServeHTTP(w, r)
	})
}
