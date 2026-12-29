package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/artifact/store"
)

// Allow links and chat embeds from other sites. Sandboxed pages have no origin,
// so their files under /c/ have their own checks.
func foreign(r *http.Request) bool {
	h := r.Header
	if h.Get("Sec-Fetch-Site") != "cross-site" || strings.HasPrefix(r.URL.Path, "/c/") {
		return false
	}
	to := h.Get("Sec-Fetch-Dest")
	return r.Method != http.MethodGet || h.Get("Sec-Fetch-Mode") != "navigate" || to != "document" && !(to == "iframe" && strings.HasPrefix(r.URL.Path, "/e/"))
}

// gone is what was here and was put in the trash or deleted.
type gone string

func (g gone) Error() string { return string(g) }

func (s *Server) who(r *http.Request) (store.Who, error) {
	name := r.Header.Get("X-Lynk-From")
	machine := name != ""
	if !machine {
		name = r.Header.Get("Tailscale-User-Login")
		if name == "" {
			name = "tailnet"
		}
	}
	if s.BeginWrite != nil && (r.Method == "GET" || r.Method == "HEAD") {
		end, err := s.BeginWrite()
		if err != nil {
			// During a move, read without registering a new writer or tracking progress.
			return store.Who{Space: s.Space, Name: name}, nil
		}
		defer end()
	}
	who, err := s.Store.Writer(r.Context(), name, machine)
	who.Job = r.Header.Get("X-Lynk-Job")
	if len(who.Job) > 200 {
		who.Job = who.Job[:200]
	}
	return who, err
}
func (s *Server) record(ctx context.Context, who store.Who, action, id string, n int, detail map[string]any) error {
	if who.ID == "" {
		return nil
	}
	if s.BeginWrite != nil {
		end, err := s.BeginWrite()
		if err != nil {
			return nil
		}
		defer end()
	}
	return s.Store.Record(ctx, who, action, id, n, detail)
}

func (s *Server) api(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := func() error {
			who, err := s.who(r)
			if err != nil {
				return err
			}
			if r.ContentLength != 0 {
				r.Body = &steady{r.Body, http.NewResponseController(w)}
			}
			return h(w, r, who)
		}()
		if err != nil {
			fail(w, r, err)
		}
	}
}

// steady gives up on an upload when nothing has arrived for a minute, however long the whole takes.
type steady struct {
	io.ReadCloser
	c *http.ResponseController
}

func (s *steady) Read(p []byte) (int, error) {
	s.c.SetReadDeadline(time.Now().Add(time.Minute))
	n, err := s.ReadCloser.Read(p)
	if err != nil {
		s.c.SetReadDeadline(time.Time{})
	}
	return n, err
}

func status(err error) int {
	var bad store.Bad
	var left gone
	var conflict store.Conflict
	var missing store.Missing
	var large *http.MaxBytesError
	switch {
	case errors.As(err, &left):
		return http.StatusGone
	case errors.Is(err, store.ErrNotFound):
		return http.StatusNotFound
	case errors.As(err, &conflict):
		return http.StatusConflict
	case errors.As(err, &missing):
		return http.StatusUnprocessableEntity
	case errors.Is(err, store.ErrFull):
		return http.StatusInsufficientStorage
	case errors.As(err, &large):
		return http.StatusRequestEntityTooLarge
	case errors.As(err, &bad):
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	code := status(err)
	body := map[string]any{"error": err.Error()}
	var conflict store.Conflict
	var missing store.Missing
	if errors.As(err, &conflict) {
		body["latest"] = conflict.Latest
	} else if errors.As(err, &missing) {
		body["missing"] = missing
	} else if code == http.StatusInternalServerError {
		if errors.Is(err, context.Canceled) {
			return
		}
		slog.Error("request failed", "method", r.Method, "route", r.Pattern, "error", err)
		body["error"] = "something went wrong here; the server's log says what"
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(body)
}

func reply(w http.ResponseWriter, v any) error {
	w.Header().Set("Content-Type", "application/json")
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	return e.Encode(v)
}

func read(w http.ResponseWriter, r *http.Request, into any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 10<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			return err
		}
		return store.Bad("the request is not what was expected: " + err.Error())
	}
	return nil
}
