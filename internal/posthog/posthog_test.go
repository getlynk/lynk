package posthog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

func TestPostHog(t *testing.T) {
	w := testnet.New(t, "hub")
	id := w.Node["hub"].Identity
	identity, e := age.GenerateX25519Identity()
	if e != nil {
		t.Fatal(e)
	}
	id.Vault = identity.String()
	if e = w.Node["hub"].Become(id); e != nil {
		t.Fatal(e)
	}
	n := w.Start("hub", project.Start)
	t.Setenv("LYNK_HOME", n.Home)
	key, old, private := node.NewKey(), node.NewKey(), node.NewKey()
	const table = `{"columns":["note","count"],"results":[["a\tb\r\nc",9007199254740993]]}`
	const empty = `{"columns":["empty"],"results":[]}`
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("Content-Type") != "application/json" || r.Method != "POST" {
			t.Error("wrong headers or method")
			w.WriteHeader(403)
			return
		}
		var payload struct {
			Query     struct{ Kind, Query string }
			Variables map[string]any
			Refresh   string
		}
		if json.NewDecoder(r.Body).Decode(&payload) != nil {
			t.Error("invalid request")
		}
		if r.URL.Path == "/api/projects/42/query/" {
			if payload.Query.Kind != "HogQLQuery" {
				t.Error("wrong kind")
			}
			switch payload.Query.Query {
			case "SELECT 1":
				if payload.Refresh != "blocking" {
					t.Error("wrong default refresh")
				}
				io.WriteString(w, table)
			case "SELECT 2":
				if payload.Refresh != "force_blocking" {
					t.Error("wrong SQL refresh")
				}
				io.WriteString(w, empty)
			default:
				t.Error("unexpected SQL")
			}
			return
		}
		name, ok := strings.CutPrefix(r.URL.Path, "/api/projects/42/endpoints/")
		name, run := strings.CutSuffix(name, "/run")
		if !ok || !run || payload.Variables == nil {
			t.Error("wrong endpoint request")
		}
		switch name {
		case "visits":
			if payload.Refresh != "force" || payload.Variables["label"] != "a=b" || payload.Variables["days"] != 7.0 || payload.Variables["code"] != "7" || payload.Variables["version"] != "1.10" || payload.Variables["share"] != 0.5 || payload.Variables["on"] != true || fmt.Sprint(payload.Variables["list"]) != "[a b]" || payload.Variables["day"] != "2026-01-01" {
				t.Error("wrong endpoint payload")
			}
			io.WriteString(w, table)
		case "more":
			if payload.Refresh != "" {
				t.Error("unexpected refresh")
			}
			io.WriteString(w, `{"columns":["visits"],"results":[[3]],"hasMore":true}`)
		case "stored":
			io.WriteString(w, `{"columns":["x"],"results":[[1]],"endpoint_materialized":true,"endpoint_materialized_at":"2026-01-01T00:00:00+00:00"}`)
		case "insight":
			io.WriteString(w, `{"results":[{"count":1}]}`)
		case "redirect":
			http.Redirect(w, r, "/should-never-follow", 307)
		case "limited":
			w.Header().Set("Retry-After", "45")
			http.Error(w, key+private, 429)
		case "denied":
			http.Error(w, key+private, 403)
		case "unauthorized":
			http.Error(w, key+private, 401)
		case "missing":
			http.Error(w, key+private, 404)
		case "typo":
			w.WriteHeader(400)
			io.WriteString(w, `{"detail":"Unknown field:\u001b[2J visit"}`)
		case "echoes":
			w.WriteHeader(400)
			fmt.Fprintf(w, `{"detail":%q}`, key)
		case "busy":
			http.Error(w, key+private, 503)
		case "error":
			fmt.Fprintf(w, `{"error":%q,"columns":["x"],"results":[]}`, key+private)
		case "unfinished":
			io.WriteString(w, `{"columns":[],"results":[],"query_status":{"complete":false}}`)
		case "failed":
			io.WriteString(w, `{"columns":[],"results":[],"query_status":{"complete":true,"error":true}}`)
		case "echo":
			fmt.Fprintf(w, `{"columns":["x"],"results":[[%q]]}`, key)
		case "bad":
			io.WriteString(w, empty+private)
		case "short":
			io.WriteString(w, `{"columns":["one","two"],"results":[[1]]}`)
		case "large":
			io.WriteString(w, empty+strings.Repeat(" ", 10<<20))
		default:
			t.Error("unexpected request")
		}
	}))
	defer s.Close()
	client.Transport = s.Client().Transport
	defer func() { client.Transport = nil }()
	call := func(want int, stdin string, args ...string) string {
		t.Helper()
		var out, log bytes.Buffer
		code := cli.Commands(Commands()).Main(t.Context(), append([]string{"posthog"}, args...), strings.NewReader(stdin), &out, &log)
		answer := out.String() + log.String()
		if strings.Contains(answer, key) || strings.Contains(answer, old) || strings.Contains(answer, private) {
			t.Fatal("private data in output")
		}
		if code != want {
			t.Fatalf("exit %d, want %d for %s: %s", code, want, args[0], answer)
		}
		return answer
	}
	call(2, old, "add", "shop", "--id", "1", "--host", "http://example.invalid", "--key-file", "-")
	call(2, old, "add", "shop", "--id", "1", "--host", s.URL, "--region", "us", "--key-file", "-")
	call(0, old+"\n", "add", "shop", "--id", "1", "--region", "eu", "--key-file", "-")
	if !strings.Contains(call(0, "", "list", "--json"), "https://eu.posthog.com") {
		t.Fatal("missing project")
	}
	call(1, key, "add", "shop", "--id", "2", "--key-file", "-")
	if got, e := project.LocalSecret(n.Node, "posthog/shop"); e != nil || string(got) != old {
		t.Fatal("duplicate add changed key")
	}
	file := filepath.Join(t.TempDir(), "input")
	if e = os.WriteFile(file, []byte(key+"\n"), 0600); e != nil {
		t.Fatal(e)
	}
	call(0, "", "set", "shop", "--id", "42", "--host", s.URL+"/", "--key-file", file)
	if b := n.Settings().Data["posthog/shop.yaml"]; strings.Contains(b, key) || strings.Contains(b, old) {
		t.Fatal("key in settings")
	}
	if got, e := n.Settings().PostHog("shop"); e != nil || got.Host != s.URL {
		t.Fatal("unexpected test host")
	}
	call(0, "", "show", "shop", "--json")
	if got := call(0, "", "query", "shop", "visits", "--var", "days=7", "--var", "label=a=b", "--var", `code="7"`, "--var", "on=true", "--var", "version=1.10", "--var", "share=0.5", "--var", `list=["a","b"]`, "--var", "day=2026-01-01", "--fresh"); got != "note\tcount\na\\tb\\r\\nc\t9007199254740993\n" {
		t.Fatal("wrong tab-separated text")
	}
	jsonOut := call(0, "SELECT 1", "query", "shop", "--sql", "-", "--json")
	var data struct {
		Columns []string
		Rows    [][]json.RawMessage
	}
	if json.Unmarshal([]byte(jsonOut), &data) != nil || len(data.Columns) != 2 || len(data.Rows) != 1 || string(data.Rows[0][1]) != "9007199254740993" {
		t.Fatal("lost data in JSON")
	}
	if e = os.WriteFile(file, []byte("SELECT 2"), 0600); e != nil {
		t.Fatal(e)
	}
	if got := call(0, "", "query", "shop", "--sql", file, "--fresh"); got != "empty\n" {
		t.Fatal("missing header")
	}
	if got := call(3, "", "query", "shop", "more"); !strings.HasPrefix(got, "visits\n3\n") || !strings.Contains(got, "more rows") {
		t.Fatal("missing partial result")
	}
	if got := call(0, "", "query", "shop", "stored", "--fresh"); !strings.Contains(got, "from 2026-01-01T00:00:00+00:00") {
		t.Fatal("stored numbers look fresh", got)
	}
	if got := call(1, "", "query", "shop", "insight"); !strings.Contains(got, "SQL endpoint") {
		t.Fatal(got)
	}
	call(2, "", "query", "shop", "visits", "--sql", "-")
	call(2, "", "query", "shop", "visits", "--var", "missing")
	call(2, "", "query", "shop", "../other")
	for _, endpoint := range []string{"denied", "unauthorized", "busy", "missing", "redirect", "error", "unfinished", "failed", "echo", "bad", "short", "large", "limited"} {
		got := call(1, "", "query", "shop", endpoint, "--json")
		if endpoint == "limited" && !strings.Contains(got, "45 seconds") {
			t.Fatal("missing retry time")
		}
	}
	if got := call(1, "", "query", "shop", "typo"); !strings.Contains(got, "Unknown field: [2J visit") {
		t.Fatal("PostHog's reason is missing or not cleaned")
	}
	call(1, "", "query", "shop", "echoes")
	s.Close()
	call(1, "", "show", "shop")
	if e = project.DropSecret(t.Context(), n.Node, "posthog/shop"); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(call(1, "", "query", "shop", "visits"), "--key-file") {
		t.Fatal("no help for missing key")
	}
	call(0, key, "set", "shop", "--key-file", "-")
	call(0, "", "rm", "shop")
	if _, e := project.LocalSecret(n.Node, "posthog/shop"); !errors.Is(e, project.ErrNoSecret) {
		t.Fatal("kept key")
	}
	if _, e := n.Settings().PostHog("shop"); !errors.Is(e, settings.ErrNone) {
		t.Fatal("kept settings")
	}
}

func TestSettings(t *testing.T) {
	const path = "posthog/shop.yaml"
	f := settings.Files{Data: map[string]string{
		"network.yaml":      settings.Encode(settings.Network{Hub: "hub"}),
		"machines/hub.yaml": settings.Encode(settings.Machine{}),
	}}
	for _, host := range []string{"http://host", "https://", "https://u@host", "https://host/query", "https://host?key", "https://host#frag", "https://host:99999"} {
		f.Data[path] = settings.Encode(settings.PostHog{Project: 1, Host: host})
		if f.Valid([]string{path}) == nil {
			t.Fatal("invalid host passed settings check")
		}
	}
	f.Data[path] = settings.Encode(settings.PostHog{Project: 0, Host: "https://host"})
	if f.Valid([]string{path}) == nil {
		t.Fatal("invalid project passed settings check")
	}
}
