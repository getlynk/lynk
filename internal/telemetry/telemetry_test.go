package telemetry

import (
	"encoding/json"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDailyPrivacy(t *testing.T) {
	t.Setenv("CI", "")
	t.Setenv("DO_NOT_TRACK", "")
	key, host, v := Key, Host, node.Version
	defer func() { Key, Host, node.Version = key, host, v }()
	n := &node.Node{Home: t.TempDir()}
	f := settings.Files{Data: map[string]string{"network.yaml": settings.Encode(settings.Network{Name: "private-name", TelemetryID: NewID()}), "machines/private-name.yaml": "address: private-address"}}
	if e := node.WriteJSON(n.Data("settings.json"), f); e != nil {
		t.Fatal(e)
	}
	if e := n.Become(node.Identity{Name: "private-name"}); e != nil {
		t.Fatal(e)
	}
	n, _ = node.OpenAt(n.Home)
	calls := make(chan string, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b, _ := io.ReadAll(r.Body); calls <- string(b) }))
	defer srv.Close()
	Key, Host, node.Version = "test", srv.URL, "dev"
	if enabled(n) {
		t.Fatal("dev must be off")
	}
	node.Version = "v1.2.3"
	for _, k := range []string{"CI", "DO_NOT_TRACK"} {
		t.Setenv(k, "1")
		if enabled(n) {
			t.Fatal(k)
		}
		t.Setenv(k, "")
	}
	Count(n, "private-event", nil)
	Count(n, "start", map[string]any{"private": "private-value"})
	before := payload(n)
	if before == nil {
		t.Fatal("no payload")
	}
	before["api_key"] = Key
	want, _ := json.Marshal(before)
	for range 2 {
		if e := send(t.Context(), n); e != nil {
			t.Fatal(e)
		}
	}
	if len(calls) != 1 {
		t.Fatal("expected one upload")
	}
	got := <-calls
	if strings.Contains(got, "private") || got != string(want) || !strings.Contains(got, `"start":1`) {
		t.Fatal("unexpected event")
	}
	off := false
	f.Data["network.yaml"] = settings.Encode(settings.Network{TelemetryID: NewID(), Telemetry: &off})
	_ = node.WriteJSON(n.Data("settings.json"), f)
	n, _ = node.OpenAt(n.Home)
	if enabled(n) {
		t.Fatal("opt-out ignored")
	}
}
