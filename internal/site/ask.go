package site

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

// Ask contains only caller-supplied fields. The gateway fills the envelope.
type Ask struct {
	Task  string          `json:"task"`
	Key   string          `json:"key"`
	Title string          `json:"title,omitempty"`
	Say   string          `json:"say,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
	After string          `json:"after,omitempty"`
}
type AppRequest struct {
	Ask             Ask
	Site, Scope, On string
	Get             bool
	Wait            int
}

func AppToken(key string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("lynk/task/site/v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

// A new site under a reused name cannot read the earlier site's answers.
func AppScope(s Site) string {
	sum := sha256.Sum256([]byte(s.Name + "\x00" + s.Salt))
	return hex.EncodeToString(sum[:])
}

func MayAsk(f settings.Files, s Site, task string) bool {
	if !active(s) || s.Salt == "" {
		return false
	}
	for _, t := range f.Tasks() {
		if (task == "" || task == t.Name) && slices.Contains(t.Sites, s.Name) && (!s.Public || t.Kind == "" || t.Kind == "text") {
			return true
		}
	}
	return false
}

func LiveApp(n *node.Node, s Site) bool {
	var live deployment
	return s.On == n.Name && active(s) && s.Salt != "" && s.Version > 0 && read(n.Data("sites", s.Name, "live.json"), &live) == nil && live.Version == s.Version && s.matches(live) && !exists(n.Data("sites", s.Name, "check-data"))
}

var appClient = &http.Client{Transport: &http.Transport{IdleConnTimeout: time.Minute, DisableCompression: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
var appSlots sync.Map

// askRead is how long an app may take to send its request.
var askRead = 10 * time.Second

func ask(home string, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(askRead))
	_ = rc.SetWriteDeadline(time.Now().Add(65 * time.Second))
	refuse := func() { http.NotFound(w, r) }
	if len(r.Header.Values("Authorization")) != 1 || r.Header.Get("Origin") != "" {
		refuse()
		return
	}
	n, err := node.OpenAt(home)
	if err != nil || n.Key == "" {
		refuse()
		return
	}
	f := n.Settings()
	var s Site
	for _, candidate := range All(f) {
		if key := Key(n, candidate); key != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+key)) == 1 {
			s = candidate
		}
	}
	if s.Name == "" || !LiveApp(n, s) {
		refuse()
		return
	}
	raw, _ := appSlots.LoadOrStore(s.Name, make(chan struct{}, 8))
	slots := raw.(chan struct{})
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		w.WriteHeader(429)
		return
	}
	q := AppRequest{Site: s.Name, Scope: AppScope(s), On: n.Name}
	switch {
	case r.Method == "POST" && r.URL.Path == "/ask":
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&q.Ask) != nil || dec.Decode(new(any)) != io.EOF || q.Ask.Task == "" || !store.ValidWorkKey(q.Ask.Key) || !MayAsk(f, s, q.Ask.Task) {
			refuse()
			return
		}
	case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/ask/"):
		q.Get = true
		q.Ask.Key = strings.TrimPrefix(r.URL.Path, "/ask/")
		if !store.ValidWorkKey(q.Ask.Key) || !MayAsk(f, s, "") {
			refuse()
			return
		}
		if v := r.URL.Query().Get("wait"); v != "" {
			secs, e := strconv.Atoi(v)
			if e != nil || secs < 0 {
				refuse()
				return
			}
			q.Wait = min(secs, 50)
		}
	default:
		refuse()
		return
	}
	// The request is here. If the limit stayed, it would end the wait for the answer and break the connection.
	_ = rc.SetReadDeadline(time.Time{})
	addr := n.Me().Address
	if ip, e := netip.ParseAddr(addr); e == nil {
		addr = net.JoinHostPort(ip.String(), node.Port)
	}
	if _, e := netip.ParseAddrPort(addr); e != nil {
		refuse()
		return
	}
	b, err := json.Marshal(q)
	if err != nil {
		refuse()
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(q.Wait+10)*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", "http://"+addr+"/task/site", bytes.NewReader(b))
	if err != nil {
		refuse()
		return
	}
	req.Header.Set("Authorization", "Bearer "+AppToken(n.Key))
	res, err := appClient.Do(req)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	defer res.Body.Close()
	if res.StatusCode == 404 {
		refuse()
		return
	}
	if res.StatusCode/100 != 2 {
		w.WriteHeader(res.StatusCode)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(res.Body, 2<<20))
}
