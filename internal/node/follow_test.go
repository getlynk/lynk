package node

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSilentPeerBeforeHeaders(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	disconnected := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		select {
		case disconnected <- struct{}{}:
		default:
		}
	}))
	defer server.Close()
	defer cancel()
	d := NewDaemon(&Node{Home: t.TempDir()})
	go d.watchOne(ctx, strings.TrimPrefix(server.URL, "http://"), 250*time.Millisecond)
	select {
	case <-disconnected:
	case <-time.After(5 * time.Second):
		t.Fatal("silent peer held the follow connection open")
	}
}
