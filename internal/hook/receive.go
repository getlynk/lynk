package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
)

const (
	HeaderLimit = 16 << 10
	bodyLimit   = 5 << 20
	smallBody   = 256 << 10
	idLimit     = 255
	readTimeout = 10 * time.Second
)

// places limit what callers can use at once. Anybody can hold a place to read by sending slowly, so there are many and
// a small body is all they hold. Large bodies and the proof with the delivery have few places of their own.
type places struct{ read, large, work chan struct{} }

func newPlaces() places {
	return places{make(chan struct{}, 64), make(chan struct{}, 8), make(chan struct{}, 8)}
}

// Overlapping Caddy reloads share a limit. Each way in has its own: slow callers from the internet
// must not keep out the devices of the network.
var receiving = map[string]places{Private: newPlaces(), Domain: newPlaces(), Funnel: newPlaces()}

func take(c chan struct{}, wait time.Duration) bool {
	select {
	case c <- struct{}{}:
		return true
	default:
	}
	if wait == 0 {
		return false
	}
	select {
	case c <- struct{}{}:
		return true
	case <-time.After(wait):
		return false
	}
}

// Handler serves exactly the way in chosen by the listener.
func Handler(home, via string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receive(w, r, home, via, readTimeout)
	})
}

func receive(w http.ResponseWriter, r *http.Request, home, via string, timeout time.Duration) {
	rc := http.NewResponseController(w)
	name, token, second := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	reject := func(code int, why string) {
		// Don't let net/http drain a slow body before sending a refusal.
		if r.ProtoMajor == 1 {
			w.Header().Set("Connection", "close")
			_ = rc.SetReadDeadline(time.Now())
		}
		record(home, name, "", why, "", false)
		w.WriteHeader(code)
	}
	at := receiving[via]
	if !take(at.read, 0) {
		reject(503, "too many requests at once")
		return
	}
	defer func() { <-at.read }()
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		reject(405, "expected POST")
		return
	}
	size := len(r.Host)
	for k, values := range r.Header {
		for _, v := range values {
			size += len(k) + len(v) + 4
		}
	}
	if size > HeaderLimit {
		reject(431, "headers over 16 KB")
		return
	}
	_ = rc.SetReadDeadline(time.Now().Add(timeout))
	rest := http.MaxBytesReader(w, r.Body, bodyLimit)
	body, err := io.ReadAll(io.LimitReader(rest, smallBody))
	if err == nil && len(body) == smallBody {
		if !take(at.large, 0) {
			reject(503, "too many large requests at once")
			return
		}
		defer func() { <-at.large }()
		var more []byte
		more, err = io.ReadAll(rest)
		body = append(body, more...)
	}
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			reject(413, "body over 5 MB")
		} else if os.IsTimeout(err) {
			reject(408, "took too long to read")
		} else {
			reject(400, "could not read the body")
		}
		return
	}
	if !take(at.work, 5*time.Second) {
		reject(503, "too many requests at once")
		return
	}
	defer func() { <-at.work }()
	n, err := node.OpenAt(home)
	if err != nil || n.Key == "" {
		w.WriteHeader(503)
		return
	}
	f := n.Settings()
	hooks := f.Hooks()
	var h settings.Hook
	for _, candidate := range hooks {
		if candidate.Name == name {
			h = candidate
		}
	}
	allowed := via == Private && h.On == n.Name || (via == Domain || via == Funnel) && h.Via == via
	// Unknown names and the wrong way in still pay for a local vault read and a signature check.
	id := h.ID
	if !allowed && len(hooks) > 0 {
		id = hooks[0].ID
	}
	b, err := project.LocalSecret(n, "hook/"+id)
	var s Secret
	loaded := err == nil && json.Unmarshal(b, &s) == nil && s.Current != ""
	now := time.Now()
	signed := proof(h.Verify, s, token, r.Header, body, now)
	rightPath := strings.HasPrefix(r.URL.Path, "/") && r.URL.EscapedPath() == r.URL.Path && second == (h.Verify == "url") && !strings.Contains(token, "/")
	refuse := func(code int, why string) {
		record(home, name, h.ID, why, "", false)
		w.WriteHeader(code)
	}
	if !loaded && len(hooks) > 0 {
		refuse(503, "the secret has not arrived on "+n.Name) // a new hook, or the hub has just moved
		return
	}
	if !allowed || !rightPath || !signed {
		why := "could not verify the sender"
		if !allowed {
			why = "wrong way in"
		}
		refuse(404, why)
		return
	}
	if h.Verify == "github" && !json.Valid(body) {
		refuse(415, "choose application/json in GitHub")
		return
	}
	if h.Paused {
		refuse(503, "the hook is stopped")
		return
	}
	if h.Verify == "github" && r.Header.Get("X-GitHub-Event") == "ping" {
		record(home, name, h.ID, "", "", true)
		w.WriteHeader(200)
		return
	}
	header := approvedHeader(r.Header, h.Verify)
	if ok, why := Match(h.Only, header, body); !ok {
		record(home, name, h.ID, "", why, false)
		w.WriteHeader(202)
		return
	}
	d := Delivery{Hook: h.ID, Via: via, At: now, Header: header, Body: body}
	switch h.Verify {
	case "standard":
		d.ID = r.Header.Get("Webhook-Id")
	case "github":
		d.ID = r.Header.Get("X-GitHub-Delivery")
	}
	if len(d.ID) > idLimit {
		refuse(400, "delivery id over 255 bytes")
		return
	}
	if d.ID == "" {
		d.ID = randomID()
	}
	m, err := f.Machine(h.On)
	if err != nil || !sendDelivery(r.Context(), m.Address, Token(n.Key), d) {
		refuse(503, "the machine could not take the delivery")
		return
	}
	w.WriteHeader(202)
}

var deliveryClient = &http.Client{
	Timeout:       10 * time.Second,
	Transport:     &http.Transport{IdleConnTimeout: time.Minute, DisableCompression: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func sendDelivery(ctx context.Context, addr, token string, d Delivery) bool {
	if ip, err := netip.ParseAddr(addr); err == nil {
		addr = net.JoinHostPort(ip.String(), node.Port)
	}
	if _, err := netip.ParseAddrPort(addr); err != nil {
		return false
	}
	data, err := json.Marshal(d)
	if err != nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://"+addr+"/hook/deliver", bytes.NewReader(data))
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := deliveryClient.Do(req)
	if err != nil {
		return false
	}
	res.Body.Close()
	return res.StatusCode == http.StatusAccepted
}

// One gateway process serves one home. Flush once per gateway tick, never
// once per bad request. Names for early refusals come from settings alone.
var totals struct {
	sync.Mutex
	home     string
	names    map[string]string
	counts   Received
	last     Received
	problems map[string]string
}

func record(home, name, id, refused, left string, ping bool) {
	totals.Lock()
	defer totals.Unlock()
	if home != totals.home {
		return
	}
	if id == "" {
		id = totals.names[name]
	}
	if id == "" || totals.names[name] != id {
		return
	}
	v := totals.counts[id]
	switch {
	case ping:
		v.LastPing = time.Now()
	case left != "":
		v.Left++
		v.LastLeft = time.Now()
		v.WhyLeft = left
	default:
		v.Refused++
		v.LastRefused = time.Now()
		v.WhyRefused = refused
	}
	totals.counts[id] = v
}

// ReportGateway records what the daemon should tell hook show and doctor.
func ReportGateway(n *node.Node, failed map[string]string, funnel string) error {
	f := n.Settings()
	names := map[string]string{}
	counts := Received{}
	problems := map[string]string{}
	network := f.Network()
	var domain bool
	for _, h := range f.Hooks() {
		names[h.Name] = h.ID
		if h.On == n.Name {
			if msg := failed[fmt.Sprintf("private%d", PrivatePort)]; msg != "" {
				problems["private"] = msg
			}
		}
		if h.Via == Domain && network.Gateway == n.Name {
			domain = true
		}
		if h.Via == Funnel && network.Funnel != nil && network.Funnel.On == n.Name && funnel != "" {
			problems[Funnel] = funnel
		}
	}
	if domain {
		if msg := failed["public"]; msg != "" {
			problems[Domain] = msg
		}
		if err := checkHookHost(f); err != nil {
			problems[Domain] = err.Error()
		}
	}
	totals.Lock()
	if totals.home != n.Home {
		totals.counts = nil
		totals.last = nil
		totals.problems = nil
	}
	for _, id := range names {
		if v, ok := totals.counts[id]; ok {
			counts[id] = v
		}
	}
	totals.home, totals.names, totals.counts = n.Home, names, counts
	write := totals.last == nil || !maps.Equal(counts, totals.last)
	if write {
		counts = maps.Clone(counts)
	}
	totals.Unlock()
	if write {
		if err := node.WriteJSON(n.State("received.json"), counts); err != nil {
			return err
		}
		totals.last = counts
	}
	if totals.problems == nil || !maps.Equal(problems, totals.problems) {
		if err := node.WriteJSON(n.State("hook-problems.json"), problems); err != nil {
			return err
		}
		totals.problems = problems
	}
	return nil
}

func startReceiver(d *node.Daemon) {
	d.Mux.HandleFunc("GET /hook/funnel", func(w http.ResponseWriter, r *http.Request) { node.Reply(w, probeFunnel(r.Context(), d.Node)) })
	d.Mux.HandleFunc("GET /hook/listener", func(w http.ResponseWriter, r *http.Request) {
		if via := r.URL.Query().Get("via"); via != Private {
			node.Reply(w, node.HookProblems(d.Node)[via])
			return
		}
		node.Reply(w, privateProblem(d.Node))
	})
	d.Every("hook gateway", time.Second, func(context.Context) error { return tellReceived(d) })
}

func tellReceived(d *node.Daemon) error {
	counts := Received{}
	if b, err := os.ReadFile(d.State("received.json")); err == nil {
		if err := json.Unmarshal(b, &counts); err != nil {
			return err
		}
	}
	current := Received{}
	for _, h := range d.Settings().Hooks() {
		if v, ok := counts[h.ID]; ok {
			current[h.ID] = v
		}
	}
	return errors.Join(d.Tell("received", current), d.Tell("hook-gateway", node.HookProblems(d.Node)))
}

func gatewayStatus(look node.Look, h settings.Hook) string {
	var problems map[string]string
	look.Part("hook-gateway", &problems)
	var issues []string
	if h.On == look.Machine && problems["private"] != "" {
		issues = append(issues, problems["private"])
	}
	if h.Via != Private && problems[h.Via] != "" {
		issues = append(issues, problems[h.Via])
	}
	return strings.Join(issues, ". ")
}

// checkListeners asks each machine that has to answer. One with an older LYNK can't.
func checkListeners(ctx context.Context, n *node.Node, f settings.Files, h settings.Hook) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ask := func(machine, via string) error {
		var problem string
		err := n.JSON(ctx, machine, "GET", "/hook/listener?via="+via, nil, &problem)
		if failed := (*node.Failed)(nil); errors.As(err, &failed) && failed.Status == http.StatusNotFound {
			return node.Fix("update_needed", machine+" runs a LYNK without hooks. Update it there", "lynk admin update", true)
		}
		if err == nil && problem != "" {
			return errors.New(problem)
		}
		return err
	}
	if h.Via == Domain {
		if err := checkHookHost(f); err != nil {
			return err
		}
		if err := ask(f.Network().Gateway, Domain); err != nil {
			return err
		}
	}
	return ask(h.On, Private)
}

func privateProblem(n *node.Node) string {
	if slices.ContainsFunc(n.Settings().Hooks(), func(h settings.Hook) bool { return h.On == n.Name }) {
		return node.HookProblems(n)["private"]
	}
	addr := n.Me().Address
	if h, _, err := net.SplitHostPort(addr); err == nil {
		addr = h
	}
	l, err := net.Listen("tcp", net.JoinHostPort(addr, fmt.Sprint(PrivatePort)))
	if err != nil {
		return fmt.Sprintf("port %d is busy on %s. Free it first", PrivatePort, n.Name)
	}
	l.Close()
	return ""
}

func checkHookHost(f settings.Files) error {
	g := f.Network()
	host := Host(f)
	if host == "" || g.Route != "tunnel" && g.Route != "port" {
		return node.Fix("domain_needed", "set up a domain first", "lynk site domain --help", false)
	}
	if _, err := f.Machine(g.Gateway); err != nil {
		return err
	}
	for _, name := range f.Names("sites") {
		var site struct {
			Public bool
			Host   string
		}
		// Read just the public address. The site package checks the full file.
		if err := (settings.Files{Data: f.Data}).Read("sites", name, &site); err != nil {
			return err
		}
		if site.Host == "" {
			site.Host = name + "." + g.Domain
		}
		if site.Public && strings.EqualFold(host, site.Host) {
			return fmt.Errorf("%s belongs to site %s. Give the site another address first", host, name)
		}
	}
	return nil
}
