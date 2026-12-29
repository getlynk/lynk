package web

import (
	"net/http"

	"github.com/getlynk/lynk/internal/artifact/store"
)

func (s *Server) status(w http.ResponseWriter, r *http.Request, who store.Who) error {
	st, err := s.Store.Status(r.Context(), who.Space)
	if err != nil {
		return err
	}
	return reply(w, map[string]any{"program": s.Version, "you": who, "url": s.Store.PublicURL(), "store": st})
}

func (s *Server) accesses(w http.ResponseWriter, r *http.Request, who store.Who) error {
	limit, err := number(r, "limit", 200, 1, 1000)
	if err != nil {
		return err
	}
	list, err := s.Store.Accesses(r.Context(), who.Space, r.FormValue("item"), limit)
	if err != nil {
		return err
	}
	return reply(w, map[string]any{"accesses": list})
}
