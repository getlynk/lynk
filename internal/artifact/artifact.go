// Package artifact keeps what was made for a person: every version, at a private link. The store is on the hub.
package artifact

import (
	"context"
	"net/http"
	"os"
	"time"

	"github.com/getlynk/lynk/internal/artifact/made"
	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/artifact/web"
	"github.com/getlynk/lynk/internal/node"
)

// Service is the open store, for the page. Nil on machines that are not the hub.
type Service struct {
	API     http.Handler // for the page's own origin: /api/artifacts…
	Content http.Handler // for the other origin: published files, by signed address
	store   *store.Store
}

// Hub is the hub's database, for what else belongs there. Nil on other machines.
func (s *Service) Hub() *store.Store {
	if s == nil {
		return nil
	}
	return s.store
}

func Start(d *node.Daemon) *Service {
	return start(d, 5<<30)
}
func start(d *node.Daemon, minFree uint64) *Service {
	background(d)
	if !d.IsHub() {
		backupService(d, nil)
		return nil
	}
	s, err := store.Open(d.Data("artifacts"))
	if err != nil {
		d.Log.Error("opening artifacts", "error", err)
		return nil
	}
	backupService(d, s)
	s.MinFree, s.MaxTotal = minFree, 50<<30
	host := "https://" + d.Me().Host
	who, err := s.Writer(context.Background(), d.Name, true)
	if err == nil && s.PublicURL() != host+":8445" {
		err = s.SetPublicURL(context.Background(), who, host+":8445")
	}
	if err != nil {
		s.Close()
		d.Log.Error("opening artifacts", "error", err)
		return nil
	}
	h := web.New(s)
	h.Version, h.ContentURL = node.Version, host+":8444"
	ctx, cancel := context.WithCancel(context.Background())
	img := &image{d: d}
	if minFree > 0 && os.Getenv("LYNK_HOME") == "" {
		img.start(h.CatchUp)
	}
	h.Begin(ctx, made.New(ctx, s.MadeDir(), img.command, img.ready.Load))
	d.Go(func(c context.Context) { <-c.Done(); cancel(); s.Close() })
	guard := func(f func(context.Context) error) func(context.Context) error {
		return func(ctx context.Context) error {
			end, err := d.BeginWrite()
			if err != nil {
				return err
			}
			defer end()
			return f(ctx)
		}
	}
	d.Every("artifact requests", 10*time.Second, guard(func(ctx context.Context) error { return deliver(ctx, d, s, who) }))
	d.Every("artifact expiry", time.Minute, guard(func(ctx context.Context) error { return s.Expire(ctx, time.Now()) }))
	d.Every("artifact check", time.Hour, guard(s.Care))
	h.BeginWrite = d.BeginWrite
	h.Space = who.Space
	routes := h.Handler()
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == "GET" || r.Method == "HEAD") && !r.URL.Query().Has("look") {
			routes.ServeHTTP(w, r)
			return
		}
		end, err := d.BeginWrite()
		if err != nil {
			http.Error(w, err.Error(), 503)
			return
		}
		defer end()
		routes.ServeHTTP(w, r)
	})
	d.Mux.Handle("/artifact/", http.StripPrefix("/artifact", api))
	page := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.Clone(r.Context())
		r.Header.Del("X-Lynk-From")
		r.Header.Del("X-Lynk-Job")
		if r.Method != "GET" && r.Method != "HEAD" && (r.Header.Get("X-Lynk") != "1" || r.Header.Get("Origin") != s.PublicURL()) {
			http.Error(w, "Use the LYNK page.", 403)
			return
		}
		api.ServeHTTP(w, r)
	})
	return &Service{API: page, Content: h.Content(), store: s}
}
