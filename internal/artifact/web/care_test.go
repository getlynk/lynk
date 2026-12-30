package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// stuck is someone who asks and doesn't read the answer.
type stuck struct {
	http.ResponseWriter
	until chan struct{}
}

func (s stuck) Write(p []byte) (int, error) { <-s.until; return len(p), nil }

func TestNobodyKeepsOthersWaiting(t *testing.T) {
	t.Parallel()
	s, until, ended := New(nil), make(chan struct{}), make(chan struct{})
	go func() { s.send(stuck{httptest.NewRecorder(), until}, 200, make([]byte, 101<<20)); close(ended) }()
	for s.sending.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	if _, err := s.document(t.Context(), "a", []byte("# Hi")); err != nil {
		t.Error("a slow reader keeps the others waiting:", err)
	}
	answer := func(size int) int {
		w := httptest.NewRecorder()
		s.send(w, 200, make([]byte, size))
		return w.Code
	}
	if small, large := answer(1000), answer(1<<20); small != 200 || large != 503 {
		t.Error("with too much on its way:", small, large)
	}
	close(until)
	<-ended
	if got := answer(1 << 20); got != 200 {
		t.Error("afterwards:", got)
	}

	done, _ := s.turn(t.Context())
	left, leave := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer leave()
	if _, err := s.document(left, "b", []byte("x")); err == nil {
		t.Error("work was done for someone who left")
	}
	done()
}
