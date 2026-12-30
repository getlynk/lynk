// Package page serves the controls on the hub. Only the gateway faces the tailnet.
package page

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/artifact"
	viewer "github.com/getlynk/lynk/internal/artifact/web"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/simulator"
	"github.com/getlynk/lynk/internal/site"
	"github.com/getlynk/lynk/web"
)

// JoinHandler is supplied by main alongside the hub handover hooks.
var JoinHandler = machine.JoinHandler

func Commands() []cli.Command {
	return []cli.Command{{Noun: "admin", Verb: "open", Summary: "open the page on this machine", Run: openPage}}
}

func openPage(c *cli.Ctx) error {
	f := c.Node.Settings()
	if runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		c.Say("This computer has no screen. Open the page on another device in your Tailscale network: %s", site.PageAddress(f))
		return nil
	}
	var ticket string
	if err := c.Node.JSON(c, f.Network().Hub, "POST", "/page/open", nil, &ticket); err != nil {
		return err
	}
	program := "xdg-open"
	if runtime.GOOS == "darwin" {
		program = "open"
	}
	if err := exec.CommandContext(c, program, site.PageAddress(f)+"/open#"+ticket).Run(); err != nil {
		return fmt.Errorf("could not open a browser with %s: %w", program, err)
	}
	return nil
}

type page struct {
	join            http.Handler
	d               *node.Daemon
	origin, content string
	place           func(context.Context, *node.Node, machine.Need) (machine.Choice, error)
	who             func(context.Context, string) (string, string, error)
	asker           func(*node.Node, *http.Request) (string, bool, error)
	run             func(context.Context, string, node.Call, io.Reader, io.Writer, io.Writer) (int, error)
	picture         func(ctx context.Context, n *node.Node, on, simulator string) ([]byte, error)
	looks           func() map[string]node.Look
	files           func() settings.Files
	ctx             context.Context
	mu              sync.Mutex
	tickets         map[string]time.Time
	sessions        map[string]session
	jobs            []*job
}
type session struct {
	ip    string
	until time.Time
}

func newPage(d *node.Daemon) *page {
	f := d.Settings()
	return &page{d: d, join: JoinHandler(d), origin: site.PageAddress(f), content: site.ContentAddress(f), place: machine.Place, who: site.Who, asker: site.Asker, run: pageRunner(d), picture: simulator.Picture, looks: d.Looks, files: d.Settings, tickets: map[string]time.Time{}, sessions: map[string]session{}}
}

func Start(d *node.Daemon, s *artifact.Service) {
	if !d.IsHub() {
		return
	}
	p := newPage(d)
	d.Mux.HandleFunc("POST /page/open", func(w http.ResponseWriter, r *http.Request) { node.Reply(w, p.ticket()) })
	d.Go(func(ctx context.Context) {
		p.ctx = ctx
		controls, content := p.handlers(s)
		var servers sync.WaitGroup
		for port, h := range map[int]http.Handler{site.PagePort: controls, site.ContentPort: content} {
			servers.Go(func() {
				srv := &http.Server{Addr: fmt.Sprintf("127.0.0.1:%d", port), Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute, BaseContext: func(net.Listener) context.Context { return ctx }}
				stop := context.AfterFunc(ctx, func() { srv.Close() })
				defer stop()
				if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
					d.Log.Error("page", "error", err)
				}
			})
		}
		servers.Wait()
	})
}

func (p *page) ticket() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, t := range p.tickets {
		if time.Now().After(t) {
			delete(p.tickets, k)
		}
	}
	for k, s := range p.sessions {
		if time.Now().After(s.until) {
			delete(p.sessions, k)
		}
	}
	key := node.NewKey()
	p.tickets[key] = time.Now().Add(time.Minute)
	return key
}

const cookie = "__Host-lynk"

func (p *page) allowed(r *http.Request, ip string) bool {
	if p.d.Key != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+p.d.Key)) == 1 {
		return true
	}
	c, err := r.Cookie(cookie)
	if err != nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.sessions[c.Value]
	return ip == s.ip && time.Now().Before(s.until)
}

// Only a one-use ticket travels in the fragment. The network key never goes to the browser.
func (p *page) exchange(w http.ResponseWriter, r *http.Request, ip string) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128))
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil || !time.Now().Before(p.tickets[string(b)]) {
		http.Error(w, "Run lynk admin open again.", 403)
		return
	}
	delete(p.tickets, string(b))
	key := node.NewKey()
	until := time.Now().Add(30 * 24 * time.Hour)
	p.sessions[key] = session{ip, until}
	http.SetCookie(w, &http.Cookie{Name: cookie, Value: key, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, Expires: until})
	w.WriteHeader(204)
}

func (p *page) handlers(s *artifact.Service) (http.Handler, http.Handler) {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/state", p.state)
	m.HandleFunc("GET /api/events", p.events)
	m.HandleFunc("POST /api/run", p.start)
	m.HandleFunc("GET /api/run/{id}", p.replay)
	m.HandleFunc("GET /api/simulator/{on}/{name}", func(w http.ResponseWriter, r *http.Request) {
		on, err := r.PathValue("on"), node.ErrAway
		var b []byte
		if l, ok := p.looks()[on]; ok && !l.Away { // never an address: the request has the network key
			b, err = p.picture(r.Context(), p.d.Node, on, r.PathValue("name"))
		}
		if err != nil {
			node.Reject(w, err, http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(b)
	})
	if p.join != nil {
		m.Handle("POST /api/join", p.join)
	}
	if s != nil && s.API != nil {
		for _, path := range []string{"/api/now", "/api/waiting", "/api/seen", "/api/asks", "/api/asks/", "/o/", "/e/", "/api/artifacts", "/api/artifacts/"} {
			m.Handle(path, p.artifacts(s.API))
		}
	}
	static := http.FileServerFS(web.Files)
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" && r.Method != "HEAD" {
			http.Error(w, "Read only.", 405)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/a/") {
			w.Header().Set("Vary", "Accept")
			if s != nil && s.API != nil && (r.URL.Query().Has("as") || viewer.Prefers(r.Header.Get("Accept")) != "html") {
				p.artifacts(s.API).ServeHTTP(w, r)
				return
			}
			r.URL.Path = "/"
		}
		if r.URL.Path == "/open" {
			r.URL.Path = "/open.html"
		}
		static.ServeHTTP(w, r)
	})
	return p.guard(m, false), p.guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s == nil || s.Content == nil || !strings.HasPrefix(r.URL.Path, "/c/") || strings.Contains(r.URL.Path, "/../") {
			http.NotFound(w, r)
			return
		}
		r.Header.Del("Cookie")
		r.Header.Del("Authorization")
		s.Content.ServeHTTP(w, r)
	}), true)
}

func (p *page) guard(next http.Handler, content bool) http.Handler {
	at := p.origin
	if content {
		at = p.content
	}
	u, _ := url.Parse(at)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if u == nil || u.Host == "" || r.Host != u.Host || p.origin == p.content {
			http.Error(w, "Wrong address.", 421)
			return
		}
		if content {
			if r.Method != "GET" && r.Method != "HEAD" {
				http.Error(w, "Read only.", 405)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		connect := "'self'"
		if strings.HasPrefix(r.URL.Path, "/simulator/") { // it talks to the Mac itself, on a new port each time
			for _, m := range p.files().Machines() {
				host := m.Address
				if at, _, err := net.SplitHostPort(host); err == nil {
					host = at
				}
				if a, err := netip.ParseAddr(host); err == nil && a.Is4() {
					connect += " https://" + a.String() + ":*"
				} else if err == nil {
					connect += " https://[" + a.String() + "]:*"
				}
			}
		}
		h.Set("Content-Security-Policy", "default-src 'self'; connect-src "+connect+"; style-src 'self' 'unsafe-inline'; img-src 'self' "+p.content+"; media-src "+p.content+"; frame-src "+p.content+"; object-src 'none'; form-action 'none'; frame-ancestors 'none'; base-uri 'none'")
		write := r.Method != "GET" && r.Method != "HEAD"
		origin := r.Header.Get("Origin")
		from := r.Header.Get("Sec-Fetch-Site")
		embed := r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/e/") && path.Clean(r.URL.Path) == r.URL.Path && r.Header.Get("Sec-Fetch-Dest") == "iframe"
		if (origin != "" && origin != at) || (write && (origin != at || r.Header.Get("X-Lynk") != "1")) || ((from == "cross-site" || from == "same-site") && r.Header.Get("Sec-Fetch-Dest") != "document" && !embed) {
			http.Error(w, "Use the LYNK page.", 403)
			return
		}
		ip, hosts, err := p.asker(p.d.Node, r)
		if err != nil || ip == "" {
			http.Error(w, "Connect to Tailscale.", 403)
			return
		}
		if r.Method == "POST" && r.URL.Path == "/api/open" {
			p.exchange(w, r, ip)
			return
		}
		bootstrap := r.Method == "GET" && (r.URL.Path == "/open" || r.URL.Path == "/open.js")
		if hosts && !bootstrap && !p.allowed(r, ip) {
			http.Error(w, "This machine runs sites or GitHub jobs. Run lynk admin open.", 403)
			return
		}
		r = r.Clone(r.Context())
		r.Header.Del("Tailscale-User-Login")
		r.Header.Set("X-Forwarded-For", ip)
		r.RemoteAddr = net.JoinHostPort(ip, "0")
		next.ServeHTTP(w, r)
	})
}

func (p *page) artifacts(api http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" && r.Method != "HEAD" || r.URL.Query().Has("look") {
			end, err := p.d.BeginWrite()
			if err != nil {
				http.Error(w, err.Error(), 503)
				return
			}
			defer end()
		}
		// T3 embeds the read-only artifact page, which supplies its own CSP.
		if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/e/") {
			var origins []string
			for _, m := range p.files().Machines() {
				host := strings.TrimSuffix(m.Host, ".")
				if m.T3 != "" && host != "" && strings.Trim(host, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-") == "" {
					origins = append(origins, "https://"+host)
				}
			}
			r = viewer.WithParents(r, origins)
			w.Header().Del("X-Frame-Options")
			w.Header().Del("Cross-Origin-Resource-Policy")
		}
		ip, _, _ := net.SplitHostPort(r.RemoteAddr)
		login, _, _ := p.who(r.Context(), ip)
		r.Header.Set("Tailscale-User-Login", login)
		api.ServeHTTP(w, r)
	})
}
