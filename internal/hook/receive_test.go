package hook

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

func TestReceiver(t *testing.T) {
	checkFilters(t)
	w := testnet.New(t, "edge")
	n := w.Node["edge"]
	key, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	n.Vault = key.String()
	if err = n.Become(n.Identity); err != nil {
		t.Fatal(err)
	}
	d := w.Start("edge", project.Start)
	raw := node.NewKey()
	save := func(id, secret string) {
		b, _ := json.Marshal(Secret{Current: secret})
		if err := project.SaveSecret(t.Context(), d.Node, "hook/"+id, b); err != nil {
			t.Fatal(err)
		}
	}
	save("gh", raw)
	save("url", raw)
	save("std", base64.StdEncoding.EncodeToString([]byte(raw)))
	var status atomic.Int32
	status.Store(202)
	got := make(chan Delivery, 10)
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.RequestURI() != "/hook/deliver" || r.Header.Get("Authorization") != "Bearer "+Token(d.Key) || r.Header.Get("X-GitHub-Event") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Lynk") != "" {
			t.Error("wrong delivery request")
		}
		var delivery Delivery
		if json.NewDecoder(r.Body).Decode(&delivery) != nil {
			t.Error("bad delivery")
		}
		got <- delivery
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(int(status.Load()))
		io.WriteString(w, "daemon diagnostics")
	}))
	defer peer.Close()
	f := d.Settings()
	f.Data = maps.Clone(f.Data)
	f.Data["machines/worker.yaml"] = settings.Encode(settings.Machine{Address: peer.Listener.Addr().String()})
	for _, h := range []settings.Hook{
		{ID: "gh", On: "worker", Verify: "github", Via: Domain, Only: []string{"kind=push"}},
		{ID: "url", On: "worker", Verify: "url", Via: Funnel},
		{ID: "std", On: "edge", Verify: "standard"},
	} {
		f.Data["hooks/"+h.ID+".yaml"] = settings.Encode(h)
	}
	reload := func() {
		if err := node.WriteJSON(n.Data("settings.json"), f); err != nil {
			t.Fatal(err)
		}
		n, err = node.OpenAt(n.Home)
		if err != nil {
			t.Fatal(err)
		}
		if err := ReportGateway(n, nil, ""); err != nil {
			t.Fatal(err)
		}
	}
	reload()
	post := func(via, path, body string, header http.Header, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Host = "hooks.example.org"
		r.Header = header.Clone()
		r.Header.Set("X-Forwarded-Host", "edge.example.ts.net")
		r.Header.Set("Cookie", "ignore")
		r.Header.Set("X-Lynk", "1")
		rec := httptest.NewRecorder()
		Handler(n.Home, via).ServeHTTP(rec, r)
		if rec.Code != want || rec.Body.Len() != 0 || rec.Header().Get("Location") != "" {
			t.Fatalf("response %d, wanted %d, %d body bytes", rec.Code, want, rec.Body.Len())
		}
		return rec
	}
	body := "{\"kind\":\"push\"}\n"
	signed := senderHeader("github", raw, body, time.Now())
	signed.Set("X-GitHub-Event", "push")
	u := "/url/" + raw
	unknown := post(Domain, "/absent", body, signed, 404)
	for _, r := range []*httptest.ResponseRecorder{
		post(Domain, "/gh", body, http.Header{}, 404), post(Domain, "/gh/extra", body, signed, 404),
		post(Funnel, "/gh", body, signed, 404), post(Private, "/gh", body, signed, 404),
		post(Domain, u, body, signed, 404), post(Funnel, "/url", body, signed, 404),
		post(Funnel, "/url/wrong", body, signed, 404), post(Funnel, u+"/extra", body, signed, 404),
		post(Domain, "/std", body, senderHeader("standard", raw, body, time.Now()), 404),
		post(Domain, "/gh", "form", signed, 404),
	} {
		if len(r.Header()) != len(unknown.Header()) {
			t.Fatal("different refusals")
		}
	}
	post(Domain, "/gh", "form", senderHeader("github", raw, "form", time.Now()), 415)
	long := signed.Clone()
	long.Set("X-GitHub-Delivery", strings.Repeat("a", idLimit+1))
	post(Domain, "/gh", body, long, 400)
	ping := signed.Clone()
	ping.Set("X-GitHub-Event", "ping")
	post(Domain, "/gh", body, ping, 200)
	post(Domain, "/gh", "{}", senderHeader("github", raw, "{}", time.Now()), 202)
	if len(got) != 0 {
		t.Fatal("unexpected delivery")
	}
	post(Domain, "/gh", body, signed, 202)
	v := <-got
	if v.Hook != "gh" || v.Via != Domain || v.ID != "evt" || string(v.Body) != body || len(v.Header) != 2 || v.Header["x-github-event"] != "push" {
		t.Fatal("wrong delivery")
	}
	for _, code := range []int32{307, 503, 200} {
		status.Store(code)
		post(Domain, "/gh", body, signed, 503)
		<-got
		if len(got) != 0 {
			t.Fatal("followed a redirect")
		}
	}
	status.Store(202)
	signed.Set("Authorization", "sender")
	post(Funnel, u, body, signed, 202)
	v = <-got
	post(Funnel, u, body, signed, 202)
	next := <-got
	if v.ID == "" || v.ID == next.ID || v.Header["authorization"] != "sender" || v.Header["x-hub-signature-256"] == "" || len(v.Header) != 4 {
		t.Fatal("URL delivery")
	}
	h, _ := f.Hook("gh")
	h.Paused = true
	f.Data["hooks/gh.yaml"] = settings.Encode(h)
	reload()
	post(Domain, "/gh", body, signed, 503)
	h.On, h.Paused = "edge", false
	f.Data["hooks/gh.yaml"] = settings.Encode(h)
	// A public hook can also be called privately on its own machine.
	m, _ := f.Machine("worker")
	f.Data["machines/edge.yaml"] = settings.Encode(m)
	reload()
	post(Private, "/gh", body, signed, 202)
	if (<-got).Via != Private {
		t.Fatal("incorrect private route")
	}
	post(Private, "/std", body, senderHeader("standard", raw, body, time.Now()), 202)
	if (<-got).ID != "evt" {
		t.Fatal("missing sender id")
	}
	reload()
	var counts Received
	b, err := os.ReadFile(n.State("received.json"))
	if err != nil || json.Unmarshal(b, &counts) != nil {
		t.Fatal("no gateway report")
	}
	reporter := node.NewDaemon(n)
	if err := tellReceived(reporter); err != nil {
		t.Fatal(err)
	}
	var reported Received
	if !reporter.Looks()[n.Name].Part("received", &reported) || !maps.Equal(counts, reported) {
		t.Fatal("gateway totals did not reach the daemon")
	}
	gh := counts["gh"]
	if len(counts) != 3 || gh.Refused != 11 || gh.Left != 1 || gh.LastPing.IsZero() || gh.LastRefused.IsZero() || gh.LastLeft.IsZero() || gh.WhyLeft == "" || gh.WhyRefused == "" {
		t.Fatalf("bad counts: %d hooks, %d refused, %d left", len(counts), gh.Refused, gh.Left)
	}
	// A machine that was the hub has no secrets for a moment. The sender should come again.
	vault := n.Data("vault")
	if err := os.Rename(vault, vault+"-old"); err != nil {
		t.Fatal(err)
	}
	post(Private, "/gh", body, signed, 503)
	post(Private, "/absent", body, signed, 503)
	if err := os.Rename(vault+"-old", vault); err != nil {
		t.Fatal(err)
	}
	delete(f.Data, "hooks/gh.yaml")
	reload()
	b, _ = os.ReadFile(n.State("received.json"))
	if strings.Contains(string(b), "\"gh\"") {
		t.Fatal("stale hook in report")
	}
}
