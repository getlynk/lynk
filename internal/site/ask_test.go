package site

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

func TestAppDoor(t *testing.T) {
	if testing.Short() {
		t.Skip("builds LYNK and starts a private daemon")
	}
	var slow time.Duration
	net := testnet.New(t, "one")
	d := net.Start("one", func(d *node.Daemon) {
		d.Own("POST", "/task/site", AppToken(d.Key), func(w http.ResponseWriter, r *http.Request) {
			var q AppRequest
			if json.NewDecoder(r.Body).Decode(&q) != nil || q.Site != "shop" || q.On != "one" || q.Ask.Key != "order" || q.Get && q.Wait != 50 {
				http.NotFound(w, r)
				return
			}
			time.Sleep(slow)
			if !q.Get {
				w.WriteHeader(202)
			}
			node.Reply(w, map[string]string{"key": "order"})
		})
	})
	s := WithSalt(Site{Name: "shop", Kind: "proxy", On: "one", Version: 1, Port: 8500, To: "127.0.0.1:8088"})
	f, err := d.Save(t.Context(), "test", "app", func(settings.Files) (map[string]string, error) {
		return map[string]string{"sites/shop.yaml": settings.Encode(s), "tasks/draft.yaml": settings.Encode(settings.Task{Kind: "text", Sites: []string{"shop"}})}, nil
	})
	must(t, err)
	must(t, node.WriteJSON(d.Data("sites", "shop", "live.json"), deployment{Version: 1, Target: "http://" + s.To}))
	must(t, writeAppEnv(d.Node, s))
	if strings.Contains(settings.Encode(vForDisplay(s)), s.Salt) {
		t.Fatal("site show exposed the site salt")
	}
	info, err := os.Stat(appFile(d.Node, s.Name))
	must(t, err)
	if info.Mode().Perm() != 0600 || strings.Contains(redact(d.Node, s.Name, AppEnv(d.Node, s)), Key(d.Node, s)) {
		t.Fatal("site key not protected")
	}
	b, err := config(d.Node)
	must(t, err)
	if !strings.Contains(string(b), "private8447") || strings.Contains(string(b), Key(d.Node, s)) {
		t.Fatal("unsafe or missing listener")
	}
	call := func(method, path, body, key string, want int) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		ask(d.Home, w, r)
		if w.Code != want || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("unexpected site response", w.Code, want)
		}
	}
	body := `{"task":"draft","key":"order","data":{"item":12}}`
	key := Key(d.Node, s)
	call("POST", "/ask", body, key, 202)
	call("GET", "/ask/order?wait=100", "", key, 200)
	call("GET", "/ask/order?wait=100", "", d.Key, 404)
	call("POST", "/ask", body, AppToken(d.Key), 404)
	call("POST", "/ask", strings.Replace(body, "draft", "other", 1), key, 404)
	call("POST", "/ask", `{"site":"other","task":"draft","key":"order"}`, key, 404)
	// An answer may take longer than the time for sending the request, and the same connection goes on after it.
	defer func(was time.Duration) { askRead = was }(askRead)
	askRead, slow = 200*time.Millisecond, 500*time.Millisecond
	door := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ask(d.Home, w, r) }))
	defer door.Close()
	for _, c := range []struct {
		method, path, body string
		want               int
	}{{"POST", "/ask", body, 202}, {"GET", "/ask/order?wait=50", "", 200}, {"GET", "/ask/order?wait=50", "", 200}} {
		r, err := http.NewRequest(c.method, door.URL+c.path, strings.NewReader(c.body))
		must(t, err)
		r.Header.Set("Authorization", "Bearer "+key)
		res, err := door.Client().Do(r)
		must(t, err)
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode != c.want {
			t.Fatal("a slow answer was cut off", c.method, res.StatusCode)
		}
	}
	slow = 0
	s.Public = true
	f.Data["tasks/draft.yaml"] = settings.Encode(settings.Task{Kind: "agent", Sites: []string{s.Name}})
	if err := validate(f, s); err == nil || !strings.Contains(err.Error(), "draft") || MayAsk(f, s, "draft") {
		t.Fatal("public site took an agent")
	}
	s.Public = false
	s.Stopped = time.Now()
	f.Data["sites/shop.yaml"] = settings.Encode(s)
	must(t, node.WriteJSON(d.Data("settings.json"), f))
	call("POST", "/ask", body, key, 404)
}
