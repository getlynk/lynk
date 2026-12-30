package site

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	_ "github.com/caddyserver/caddy/v2/modules/filestorage"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/hook"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/t3"
	"golang.org/x/crypto/bcrypt"
)

const PagePort, ContentPort = 8941, 8942
const tunnelPort = 8943

func local(port int) string { return fmt.Sprintf("127.0.0.1:%d", port) }
func origin(f settings.Files, name string, port int) string {
	m, _ := f.Machine(name)
	return fmt.Sprintf("https://%s:%d", strings.TrimSuffix(m.Host, "."), port)
}
func PageAddress(f settings.Files) string    { return origin(f, f.Network().Hub, 8445) }
func ContentAddress(f settings.Files) string { return origin(f, f.Network().Hub, 8444) }
func publicName(f settings.Files, s Site) string {
	if s.Host != "" {
		return s.Host
	}
	return s.Name + "." + f.Network().Domain
}
func Address(f settings.Files, s Site) string {
	if s.Public {
		return "https://" + publicName(f, s)
	}
	return origin(f, s.On, s.Port)
}

func hostIP(addr string) string {
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	return addr
}
func tail(ip string) bool {
	a, err := netip.ParseAddr(ip)
	return err == nil && (netip.MustParsePrefix("100.64.0.0/10").Contains(a) || netip.MustParsePrefix("fd7a:115c:a1e0::/48").Contains(a))
}

// PageToken authenticates the gateway on the private loopback hop.
func PageToken(key string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("lynk/page/gateway/v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

func Asker(n *node.Node, r *http.Request) (ip string, hosts bool, err error) {
	from := net.ParseIP(hostIP(r.RemoteAddr))
	proof := r.Header.Get("X-Lynk-Gateway")
	r.Header.Del("X-Lynk-Gateway")
	if !from.IsLoopback() || n.Key == "" || !hmac.Equal([]byte(proof), []byte(PageToken(n.Key))) {
		return "", false, errors.New("use the page through the gateway")
	}
	ip = r.Header.Get("X-Forwarded-For")
	if !tail(ip) {
		return "", false, errors.New("no tailnet address from the gateway")
	}
	return ip, stranger(r.Context(), n.Settings(), ip, ""), nil
}

func stranger(ctx context.Context, f settings.Files, ip, device string) bool {
	var strangers []settings.Machine // they run containers that may not reach the controls
	for _, s := range All(f) {
		m, _ := f.Machine(s.On)
		strangers = append(strangers, m)
	}
	for _, m := range f.Machines() {
		if f.RunsJobs(m) {
			strangers = append(strangers, m)
		}
	}
	for _, m := range strangers {
		if hostIP(m.Address) == ip {
			return true
		}
	}
	// A machine's second tailnet address must not bypass the page check.
	if device == "" && strings.Contains(ip, ":") {
		var e error
		_, device, e = Who(ctx, ip)
		if e != nil || device == "" {
			return true
		}
	}
	if device != "" {
		for _, m := range strangers {
			if strings.EqualFold(device, m.Name) || strings.EqualFold(device, strings.Split(m.Host, ".")[0]) {
				return true
			}
		}
	}
	return false
}

type identity struct {
	login, device string
	until         time.Time
}

var people sync.Map

func Who(ctx context.Context, ip string) (login, device string, err error) {
	if !tail(ip) {
		return "", "", errors.New("expected a tailnet address")
	}
	if v, ok := people.Load(ip); ok && time.Now().Before(v.(identity).until) {
		id := v.(identity)
		return id.login, id.device, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	b, err := node.Tailscale(ctx, "whois", "--json", ip).Output()
	if err != nil {
		return "", "", err
	}
	var w struct {
		UserProfile struct{ LoginName string }
		Node        struct {
			Name     string
			Tags     []string
			Hostinfo struct{ Hostname string }
		}
	}
	if err = json.Unmarshal(b, &w); err != nil {
		return "", "", err
	}
	login, device = w.UserProfile.LoginName, strings.Split(w.Node.Name, ".")[0]
	if len(w.Node.Tags) != 0 || login == "tagged-devices" {
		login = ""
	}
	if device == "" {
		device = w.Node.Hostinfo.Hostname
	}
	people.Store(ip, identity{login, device, time.Now().Add(2 * time.Minute)})
	return
}

// Only the host chooses a local upstream. A public gateway can send traffic
// only to the private HTTPS listener of that exact site.
type route struct {
	Disks                                       *disks `json:",omitempty"`
	ID, Home                                    string
	Site, Kind                                  string `json:",omitempty"`
	Root, Target, Password, PublicName, Gateway string
	Forward, Tunnel, Control                    bool
	Dial, PageToken                             string
	Hooks                                       bool   `json:",omitempty"`
	Who                                         string `json:",omitempty"`
	Apps                                        bool   `json:",omitempty"`
	transport                                   *http.Transport
}

// Dial the registered IP while verifying the certificate against the name.
// The gateway must not send a site request through a system HTTP proxy.
func (h *route) Provision(caddy.Context) error {
	h.transport = &http.Transport{IdleConnTimeout: 90 * time.Second}
	if h.Dial != "" {
		h.transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, h.Dial)
		}
	}
	return nil
}
func (h *route) Cleanup() error {
	if h.transport != nil {
		h.transport.CloseIdleConnections()
	}
	return nil
}
func init() { caddy.RegisterModule(route{}) }
func (route) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "http.handlers.lynk", New: func() caddy.Module { return new(route) }}
}

type confirmation struct {
	sync.Mutex
	until time.Time
	ok    bool
}

var confirmed sync.Map

func (h route) confirm(ctx context.Context) bool {
	key := h.Home + "|" + h.ID + "|" + h.Target
	raw, _ := confirmed.LoadOrStore(key, &confirmation{})
	v := raw.(*confirmation)
	v.Lock()
	defer v.Unlock()
	if time.Now().After(v.until) {
		n, e := node.OpenAt(h.Home)
		if e == nil {
			// The answer counts for others too: neither a visitor who leaves nor a slow Docker may change it.
			if ok, known := ownership(context.WithoutCancel(ctx), n, h.ID, h.Target); known {
				v.ok = ok
			}
		}
		v.until = time.Now().Add(2 * time.Second)
		time.AfterFunc(3*time.Second, func() {
			v.Lock()
			defer v.Unlock()
			if time.Now().After(v.until) {
				confirmed.CompareAndDelete(key, v)
			}
		})
	}
	return v.ok
}

// URL.Path is already decoded once. Some upstream routers decode it again.
func reservedPath(p string) bool {
	for range 5 {
		p = strings.ReplaceAll(p, "\\", "/")
		for _, candidate := range []string{p, path.Clean("/" + p)} {
			first, _, _ := strings.Cut(strings.TrimLeft(candidate, "/"), "/")
			if strings.EqualFold(first, ".lynk") {
				return true
			}
		}
		next, err := url.PathUnescape(p)
		if err != nil || next == p {
			return false
		}
		p = next
	}
	return true
}

func (h route) identify(out *http.Request, ip string) {
	for _, headers := range []http.Header{out.Header, out.Trailer} {
		for name := range headers {
			switch strings.ToLower(strings.ReplaceAll(name, "_", "-")) {
			case "x-lynk-user", "x-lynk-device", "x-lynk-time", "x-lynk-sign":
				delete(headers, name)
			}
		}
	}
	if h.Who == "" || h.Forward || h.PublicName != "" || !tail(ip) {
		return
	}
	n, err := node.OpenAt(h.Home)
	if err != nil {
		return
	}
	f := n.Settings()
	s, err := Get(f, h.Who)
	key := Key(n, s)
	if err != nil || !s.Who || s.Public || !active(s) || s.On != n.Name || key == "" {
		return
	}
	ctx, cancel := context.WithTimeout(out.Context(), 500*time.Millisecond)
	defer cancel()
	user, device, err := Who(ctx, ip)
	if err != nil || user == "" || device == "" || stranger(ctx, f, ip, device) {
		return
	}
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(key))
	fmt.Fprintf(mac, "%s\n%s\n%s\n%s\n%s\n%s", stamp, user, device, out.Method, out.Host, out.URL.RequestURI())
	out.Header.Set("X-Lynk-User", user)
	out.Header.Set("X-Lynk-Device", device)
	out.Header.Set("X-Lynk-Time", stamp)
	out.Header.Set("X-Lynk-Sign", hex.EncodeToString(mac.Sum(nil)))
}

func (h route) ServeHTTP(w http.ResponseWriter, r *http.Request, _ caddyhttp.Handler) error {
	if h.Apps {
		ask(h.Home, w, r)
		return nil
	}
	if h.Hooks {
		via := hook.Private
		if h.PublicName != "" {
			via = hook.Domain
		}
		hook.Handler(h.Home, via).ServeHTTP(w, r)
		return nil
	}
	if !h.Control && reservedPath(r.URL.Path) {
		http.NotFound(w, r)
		return nil
	}
	ip := hostIP(r.RemoteAddr)
	forwarded := r.Header.Get("X-Lynk-Site")
	if h.Forward {
		if h.Tunnel {
			ip = r.Header.Get("CF-Connecting-IP")
			if net.ParseIP(ip) == nil {
				ip = hostIP(r.RemoteAddr)
			}
		}
	} else if forwarded != "" {
		if h.Control || h.PublicName == "" || forwarded != h.PublicName || ip != h.Gateway {
			http.NotFound(w, r)
			return nil
		}
		ip = r.Header.Get("X-Forwarded-For")
		r.Host = h.PublicName
	}
	if h.Password != "" {
		user, pw, ok := r.BasicAuth()
		if !ok || user != "site" || bcrypt.CompareHashAndPassword([]byte(h.Password), []byte(pw)) != nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="site"`)
			w.WriteHeader(401)
			return nil
		}
		r.Header.Del("Authorization")
	}
	if h.ID != "" {
		if h.Disks != nil && !h.Disks.current() || !h.confirm(r.Context()) {
			h.unavailable(w, r, http.StatusServiceUnavailable)
			return nil
		}
	}
	if h.Root != "" {
		if hidden(r.URL.Path) {
			http.NotFound(w, r)
			return nil
		}
		file := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if file == "" {
			file = "."
		}
		f, e := os.OpenInRoot(h.Root, file)
		if e != nil {
			http.NotFound(w, r)
			return nil
		}
		defer f.Close()
		info, e := f.Stat()
		if e == nil && info.IsDir() {
			if !strings.HasSuffix(r.URL.Path, "/") {
				http.Redirect(w, r, path.Base(r.URL.Path)+"/", http.StatusMovedPermanently)
				return nil
			}
			f, e = os.OpenInRoot(h.Root, path.Join(file, "index.html"))
			if e == nil {
				defer f.Close()
				info, e = f.Stat()
			}
		}
		if e != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return nil
		}
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
		return nil
	}
	if h.Target == "" {
		http.NotFound(w, r)
		return nil
	}
	target, err := url.Parse(h.Target)
	if err != nil {
		return err
	}
	p := httputil.ReverseProxy{FlushInterval: -1, ErrorLog: log.New(io.Discard, "", 0), Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(target)
		out := pr.Out
		out.Header.Del("X-Lynk-Gateway")
		if h.PageToken != "" {
			out.Header.Set("X-Lynk-Gateway", h.PageToken)
		}
		out.Header.Del("X-Lynk-Site")
		out.Header.Del("Forwarded")
		out.Header.Del("CF-Connecting-IP")
		out.Header.Set("X-Real-IP", ip)
		out.Header.Set("X-Forwarded-For", ip)
		out.Header.Set("X-Forwarded-Proto", "https")
		out.Header.Set("X-Forwarded-Host", r.Host)
		if h.Forward {
			out.Header.Set("X-Lynk-Site", h.PublicName)
		} else {
			out.Host = r.Host
		}
		if !h.Control {
			h.identify(out, ip)
			var keep []string
			for c := range strings.SplitSeq(strings.Join(out.Header.Values("Cookie"), ";"), ";") {
				c = strings.TrimSpace(c)
				if name, _, _ := strings.Cut(c, "="); c != "" && !controlCookie(name) {
					keep = append(keep, c)
				}
			}
			if out.Header.Del("Cookie"); len(keep) > 0 {
				out.Header.Set("Cookie", strings.Join(keep, "; "))
			}
		}
	}}
	if !h.Control {
		p.ModifyResponse = func(r *http.Response) error {
			set := r.Header.Values("Set-Cookie")
			r.Header.Del("Set-Cookie")
			for _, line := range set {
				if name, _, _ := strings.Cut(line, "="); !controlCookie(strings.TrimSpace(name)) {
					r.Header.Add("Set-Cookie", line)
				}
			}
			return nil
		}
	}
	if h.transport != nil {
		p.Transport = h.transport
	}
	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, _ error) {
		if r.Context().Err() != nil {
			return
		}
		h.unavailable(w, r, http.StatusBadGateway)
	}
	p.ServeHTTP(w, r)
	return nil
}

func (h route) unavailable(w http.ResponseWriter, r *http.Request, status int) {
	w.Header().Set("Cache-Control", "no-store")
	public := h.PublicName != "" || h.Forward
	name := cmp.Or(h.Site, "This site")
	if public {
		name = cmp.Or(h.PublicName, "This site")
	} else if h.Control {
		name = "LYNK"
	}
	heading := name + " is not answering"
	if status == http.StatusServiceUnavailable {
		heading = name + " is unavailable"
	}
	reason := "The app behind this link is not answering right now."
	if public {
		reason = "The server behind this address is not answering right now. Try again in a moment."
	} else if h.Control {
		reason = "This service is starting or not answering right now. Try again in a moment."
	} else if h.Kind == "proxy" {
		reason = "The dev server behind this link is not running or stopped listening."
	}
	hint := ""
	if !public && !h.Control && h.Site != "" {
		hint = fmt.Sprintf("Check it with <code>lynk site show %s</code> or <code>lynk site logs %s</code>.", html.EscapeString(h.Site), html.EscapeString(h.Site))
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	if strings.Contains(accept, "application/json") && !strings.Contains(accept, "text/html") {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		if r.Method == http.MethodHead {
			return
		}
		body := object{"error": heading, "detail": reason}
		if !public && !h.Control && h.Site != "" {
			body["site"] = h.Site
		}
		_ = json.NewEncoder(w).Encode(body)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	hintHTML := ""
	if hint != "" {
		hintHTML = "<p class=\"hint\">" + hint + "</p>"
	}
	fmt.Fprintf(w, `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>%s</title>
<style>
body{margin:0;min-height:100vh;display:grid;place-items:center;padding:24px;font:15px/1.5 -apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;background:Canvas;color:CanvasText}
main{max-width:440px;width:100%%}
h1{margin:0 0 8px;font-size:20px;line-height:1.3}
p{margin:0 0 12px;color:GrayText}
.hint{font-size:13px}
code{font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:12px}
.actions{margin-top:20px;display:flex;align-items:center;gap:12px}
a{display:inline-block;padding:8px 14px;border-radius:8px;border:1px solid ButtonBorder;color:inherit;text-decoration:none;font-size:14px}
small{color:GrayText;font-size:12px}
</style>
</head>
<body>
<main>
<h1>%s</h1>
<p>%s</p>
%s
<div class="actions"><a href="">Try again</a><small>HTTP %d</small></div>
</main>
</body>
</html>
`, html.EscapeString(heading), html.EscapeString(heading), html.EscapeString(reason), hintHTML, status)
}

// A browser sends the cookies of a machine to every port of it, so a site would get the sign-ins of the page and of T3 Code.
func controlCookie(name string) bool {
	return name == "__Host-lynk" || strings.HasPrefix(name, "t3_session")
}

type object = map[string]any

func rule(host string, h route) object {
	return object{"match": []object{{"host": []string{host}}}, "handle": []any{struct {
		Handler string `json:"handler"`
		route
	}{"lynk", h}}, "terminal": true}
}
func publicRule(f settings.Files, s Site, m settings.Machine) object {
	name := publicName(f, s)
	return rule(name, route{Site: s.Name, Kind: s.Kind, Forward: true, Tunnel: f.Network().Route == "tunnel", PublicName: name, Target: origin(f, s.On, s.Port), Dial: net.JoinHostPort(hostIP(m.Address), fmt.Sprint(s.Port))})
}
func config(n *node.Node) ([]byte, error) {
	f := n.Settings()
	network := f.Network()
	gateway, _ := f.Machine(network.Gateway)
	servers := object{}
	host := strings.TrimSuffix(n.Me().Host, ".")
	ip := hostIP(n.Me().Address)
	addresses := []string{ip}
	if tail(ip) {
		interfaces, _ := net.Interfaces()
		for _, iface := range interfaces {
			addrs, _ := iface.Addrs()
			var local []string
			ours := false
			for _, a := range addrs {
				v, _, _ := strings.Cut(a.String(), "/")
				if v == ip {
					ours = true
				} else if tail(v) {
					local = append(local, v)
				}
			}
			if ours {
				addresses = append(addresses, local...)
			}
		}
	}
	private := func(port int, h route) {
		if !tail(ip) && !net.ParseIP(ip).IsLoopback() {
			return
		}
		var listen []string
		for _, address := range addresses {
			listen = append(listen, net.JoinHostPort(address, fmt.Sprint(port)))
		}
		server := object{"listen": listen, "routes": []object{rule(host, h)}, "automatic_https": object{"disable_redirects": true}}
		if h.Hooks || h.Apps {
			server["max_header_bytes"] = hook.HeaderLimit
			server["read_header_timeout"] = "10s"
		}
		servers[fmt.Sprintf("private%d", port)] = server
	}
	if n.IsHub() {
		private(8445, route{Control: true, PageToken: PageToken(n.Key), Target: "http://" + local(PagePort)})
		private(8444, route{Control: true, Target: "http://" + local(ContentPort)})
	}
	if port := t3.Port(n); port > 0 {
		private(8443, route{Control: true, Target: "http://" + local(port)}) // T3 Code in the browser; it asks for its own pairing
	}
	if localHooks(f, n.Name) {
		private(hook.PrivatePort, route{Hooks: true, Home: n.Home})
	}
	if slices.ContainsFunc(All(f), func(s Site) bool { return s.On == n.Name && (len(s.Tools) > 0 || MayAsk(f, s, "")) }) {
		private(AppPort, route{Apps: true, Home: n.Home})
	}
	var public []object
	for _, s := range All(f) {
		if !active(s) || !sitePort(s.Port) {
			continue
		}
		if s.On == n.Name {
			var live deployment
			if mounted(s) != nil {
				continue
			}
			if read(n.Data("sites", s.Name, "live.json"), &live) != nil || live.Version != s.Version || !s.matches(live) || exists(n.Data("sites", s.Name, "check-data")) {
				continue
			}
			if s.Kind == "proxy" && (validate(f, s) != nil || live.Target != "http://"+s.To) {
				continue
			}
			h := route{Site: s.Name, Kind: s.Kind, Root: live.Root, Target: live.Target, Password: s.Password}
			if containerized(s) {
				if live.ID == "" {
					continue
				}
				if s.guarded() {
					h.Disks = &live.Disks
				}
				h.ID = live.ID
				h.Home = n.Home
			}
			if s.Public {
				h.PublicName = publicName(f, s)
				h.Gateway = hostIP(gateway.Address)
			} else if s.Who {
				h.Home, h.Who = n.Home, s.Name
			}
			private(s.Port, h)
		}
		if network.Gateway == n.Name && s.Public && domainOK(publicName(f, s)) {
			m, err := f.Machine(s.On)
			if err != nil || !tail(hostIP(m.Address)) && !net.ParseIP(hostIP(m.Address)).IsLoopback() {
				continue
			}
			public = append(public, publicRule(f, s, m))
		}
	}
	showHooks := network.Gateway == n.Name && domainHooks(f) && domainOK(hook.Host(f)) && hookSite(f) == ""
	if showHooks {
		name := hook.Host(f)
		public = append(public, rule(name, route{Hooks: true, Home: n.Home, PublicName: name}))
	}
	if len(public) > 0 {
		addr := ":443"
		server := object{"routes": public}
		if showHooks {
			server["read_header_timeout"] = "10s"
			if len(public) == 1 {
				server["max_header_bytes"] = hook.HeaderLimit
			}
		}
		if network.Route == "tunnel" {
			addr = local(tunnelPort)
			server["automatic_https"] = object{"disable": true}
		}
		server["listen"] = []string{addr}
		servers["public"] = server
	}
	return json.Marshal(object{"admin": object{"disabled": true, "config": object{"persist": false}}, "storage": object{"module": "file_system", "root": n.Data("certificates")}, "apps": object{"http": object{"servers": servers}}})
}

// A bad new listener must not prevent other servers from starting. Keep
// listeners that already work and retry only the missing ones with backoff.
type gateway struct {
	before string
	failed map[string]string
	retry  time.Time
	delay  time.Duration
}

func (g *gateway) load(b []byte) error {
	if string(b) == g.before && (len(g.failed) == 0 || time.Now().Before(g.retry)) {
		return nil
	}
	if len(g.failed) == 0 && caddy.Load(b, false) == nil {
		g.before = string(b)
		g.failed = nil
		return nil
	}
	var cfg object
	if err := json.Unmarshal(b, &cfg); err != nil {
		return err
	}
	app := cfg["apps"].(object)["http"].(object)
	servers := app["servers"].(object)
	working := object{}
	app["servers"] = working
	keys := slices.Sorted(maps.Keys(servers))
	// Start with everything that loaded on the previous attempt.
	retry := []string{}
	for _, key := range keys {
		if len(g.failed) > 0 && g.failed[key] == "" {
			working[key] = servers[key]
		} else {
			retry = append(retry, key)
		}
	}
	if len(working) > 0 {
		base, _ := json.Marshal(cfg)
		if caddy.Load(base, false) != nil {
			retry = keys
			working = object{}
			app["servers"] = working
		}
	}
	failed := map[string]string{}
	for _, key := range retry {
		working[key] = servers[key]
		data, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		if err = caddy.Load(data, false); err != nil {
			delete(working, key)
			failed[key] = fmt.Sprintf("%s could not listen. %v", key, err)
		}
	}
	g.before = string(b)
	g.failed = failed
	if len(failed) > 0 {
		g.delay = min(time.Minute, max(time.Second, 2*g.delay))
		g.retry = time.Now().Add(g.delay)
	} else {
		g.delay = 0
	}
	return nil
}
func gatewayErrors(n *node.Node) map[string]string {
	var failures map[string]string
	read(n.State("listeners.json"), &failures)
	return failures
}
func (j *job) listener(ctx context.Context, s Site) error {
	problems := gatewayErrors(j.Node)
	if msg := problems["private"+strconv.Itoa(s.Port)]; msg != "" {
		return errors.New(msg)
	}
	if !s.Public {
		return nil
	}
	if gateway := j.Settings().Network().Gateway; gateway != j.Name {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if err := j.JSON(ctx, gateway, "GET", "/site/listeners", nil, &problems); err != nil {
			return err
		}
	}
	if msg := problems["public"]; msg != "" {
		return errors.New(msg)
	}
	return nil
}

// serving is which deployment of each site the gateway shows, in routes.json for whoever waits for a switch.
func serving(n *node.Node) map[string]string {
	out := map[string]string{}
	f := n.Settings()
	for _, s := range All(f) {
		var live deployment
		if s.On == n.Name && active(s) && read(n.Data("sites", s.Name, "live.json"), &live) == nil && live.Version == s.Version {
			out[s.Name] = live.Slot
		}
	}
	return out
}

// routed waits until the gateway shows this deployment, so that an address works as soon as it is given to somebody.
func (j *job) routed(ctx context.Context, slot string) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	for {
		var routes map[string]string
		if err := read(j.State("routes.json"), &routes); err != nil || routes[j.name] == slot {
			return // without a gateway there is nothing to wait for
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}
func runGateway(c *cli.Ctx) error {
	_ = node.WriteFile(c.Node.State("gateway-version"), []byte(node.Version))
	defer caddy.Stop()
	var mu sync.Mutex
	var funnel string
	var tasks sync.WaitGroup
	ctx, cancel := context.WithCancel(c)
	defer tasks.Wait()
	defer cancel()
	tasks.Go(func() {
		hook.KeepFunnel(ctx, c.Node.Home, func(problem string) {
			mu.Lock()
			funnel = problem
			mu.Unlock()
		})
	})
	var g gateway
	var last string
	pending := true
	var routes map[string]string
	for {
		n, err := node.OpenAt(c.Node.Home)
		if err == nil {
			next := serving(n)
			var b []byte
			b, err = config(n)
			if err == nil {
				old := g.failed
				err = g.load(b)
				mu.Lock()
				problem := funnel
				mu.Unlock()
				err = errors.Join(err, hook.ReportGateway(n, g.failed, problem))
				if pending || !maps.Equal(old, g.failed) {
					for k, v := range g.failed {
						if old[k] != v {
							c.Note("%s", v)
						}
					}
					if e := node.WriteJSON(n.State("listeners.json"), g.failed); e != nil {
						err = fmt.Errorf("cannot write gateway status. %w", e)
						pending = true
					} else {
						pending = false
					}
				}
				if err == nil && (routes == nil || !maps.Equal(routes, next)) {
					if err = node.WriteJSON(n.State("routes.json"), next); err == nil {
						routes = next
					}
				}
			}
		}
		if err != nil && err.Error() != last {
			last = err.Error()
			c.Note("Gateway could not reload. %v", err)
		}
		select {
		case <-c.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}
