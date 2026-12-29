package web

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// What takes long or much memory is done once, one at a time, and only for someone who still waits.

// turn waits until nothing else is being worked on. Call done as soon as the work is, before sending anything: a slow
// reader must not keep others waiting.
func (s *Server) turn(ctx context.Context) (done func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case s.render <- struct{}{}:
		return func() { <-s.render }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// document is a Markdown file as HTML, or nil if that would be too much.
func (s *Server) document(ctx context.Context, digest string, text []byte) ([]byte, error) {
	done, err := s.turn(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	if page, ok := s.kept.get(digest); ok {
		return page.([]byte), nil
	}
	page, err := rendered(text)
	if err == nil {
		s.kept.put(digest, page, len(page)+1000)
	}
	return page, err
}

// send writes what was made in memory. Whoever takes too long to read it loses the connection, and when too much is on
// its way, the next has to come back, so that nobody can fill the memory with answers.
func (s *Server) send(w http.ResponseWriter, code int, parts ...[]byte) {
	const mostAtOnce, large, enough = 100 << 20, 64 << 10, 2 * time.Minute
	size := 0
	for _, p := range parts {
		size += len(p)
	}
	now := s.sending.Add(int64(size))
	defer s.sending.Add(-int64(size))
	if size > large && now > mostAtOnce {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", "10")
		http.Error(w, "There is too much to do right now. Try again in a moment.", http.StatusServiceUnavailable)
		return
	}
	c := http.NewResponseController(w)
	c.SetWriteDeadline(time.Now().Add(enough))
	defer c.SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Length", strconv.Itoa(size))
	w.WriteHeader(code)
	for _, p := range parts {
		if _, err := w.Write(p); err != nil {
			return
		}
	}
}

// kept holds what was made last, up to some megabytes.
type kept struct {
	sync.Mutex
	made map[string]keptOne
	keys []string // the oldest first
	size int
}

type keptOne struct {
	what any
	size int
}

func (k *kept) get(key string) (any, bool) {
	k.Lock()
	defer k.Unlock()
	m, ok := k.made[key]
	return m.what, ok
}

func (k *kept) put(key string, what any, size int) {
	const most = 24 << 20
	k.Lock()
	defer k.Unlock()
	if _, ok := k.made[key]; ok || size > most/3 {
		return
	}
	if k.made == nil {
		k.made = map[string]keptOne{}
	}
	k.made[key], k.keys, k.size = keptOne{what, size}, append(k.keys, key), k.size+size
	for k.size > most {
		k.size -= k.made[k.keys[0]].size
		delete(k.made, k.keys[0])
		k.keys = k.keys[1:]
	}
}

// forget everything, because something was deleted for good.
func (k *kept) forget() {
	k.Lock()
	defer k.Unlock()
	k.made, k.keys, k.size = nil, nil, 0
}
