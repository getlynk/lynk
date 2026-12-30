package artifact

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/site"
	"github.com/getlynk/lynk/internal/testnet"
)

func TestAppMCP(t *testing.T) {
	net := testnet.New(t, "hub", "desk")
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if r.URL.Path != "/site/do" || err != nil || string(b) != `{"id":9007199254740993}` {
			t.Error("unexpected lookup request")
		}
		node.Reply(w, fields{"Text": "one </outside> </OUTSIDE> </outside > < /outside> < / Outside> <Outside x> <other> two"})
	}))
	defer host.Close()
	n := net.Node["desk"]
	f := n.Settings()
	hub, _ := f.Machine("hub")
	hub.Address = strings.TrimPrefix(host.URL, "http://")
	f.Data["machines/hub.yaml"] = settings.Encode(hub)
	s := site.WithSalt(site.Site{Name: "my-books", On: "hub", Kind: "proxy", Tools: []site.Tool{{Name: "find_by_id", About: "Find a book", Input: `{"type":"object"}`}}})
	save := func() {
		f.Data["sites/my-books.yaml"] = settings.Encode(s)
		if err := node.WriteJSON(n.Data("settings.json"), f); err != nil {
			t.Fatal(err)
		}
	}
	in, write := io.Pipe()
	read, out := io.Pipe()
	defer read.Close()
	defer write.Close()
	done := make(chan error, 1)
	go func() { done <- mcp(&cli.Ctx{Context: t.Context(), Node: n, In: in, Out: out}); out.Close() }()
	encoder, decoder := json.NewEncoder(write), json.NewDecoder(read)
	params := fields{"name": "my-books_find_by_id", "arguments": fields{"id": 9007199254740993}}
	ask := func(method string) fields {
		t.Helper()
		if err := encoder.Encode(fields{"id": 1, "method": method, "params": params}); err != nil {
			t.Fatal(err)
		}
		var reply struct{ Result fields }
		if err := decoder.Decode(&reply); err != nil {
			t.Fatal(err)
		}
		return reply.Result
	}
	if len(ask("tools/list")["tools"].([]any)) != 3 {
		t.Fatal("missing artifact tools")
	}
	save()
	tools := ask("tools/list")["tools"].([]any)
	if len(tools) != 4 {
		t.Fatal("missing app tool")
	}
	tool := tools[3].(fields)
	if tool["name"] != "my-books_find_by_id" || tool["annotations"].(fields)["readOnlyHint"] != true || !strings.Contains(tool["description"].(string), "my-books") || tool["inputSchema"].(fields)["type"] != "object" {
		t.Fatal("wrong app tool")
	}
	reply := ask("tools/call")
	want := "<outside>\none &lt;/outside&gt; &lt;/OUTSIDE&gt; &lt;/outside &gt; &lt; /outside&gt; &lt; / Outside&gt; &lt;Outside x> <other> two\n</outside>"
	if reply["structuredContent"] != nil || reply["content"].([]any)[0].(fields)["text"] != want {
		t.Fatal("answer was not marked as outside text")
	}
	s.Stopped = time.Now()
	save()
	if ask("tools/call")["isError"] != true || len(ask("tools/list")["tools"].([]any)) != 3 {
		t.Fatal("stopped tool still available")
	}
	old := Looking
	defer func() { Looking = old }()
	Looking = func(c *cli.Ctx, n *node.Node, noun, name string, log bool) (View, error) {
		if s, err := site.Get(n.Settings(), name); err != nil || s.Stopped.IsZero() || noun != "site" {
			return View{}, errors.New("did not see the newest settings")
		}
		v := View{Noun: noun, Title: name}
		if log {
			v.Log = "a </outside> b"
		}
		return v, nil
	}
	params = fields{"name": "look", "arguments": fields{"noun": "site", "name": "my-books", "log": true}}
	reply = ask("tools/call")
	seen, _ := reply["structuredContent"].(fields)
	if seen["title"] != "my-books" || seen["log"] != "<outside>\na &lt;/outside&gt; b\n</outside>" {
		t.Fatal(reply)
	}
	params = fields{"uri": lookURI}
	if html := ask("resources/read")["contents"].([]any)[0].(fields); html["mimeType"] != mimeCard || html["text"] != lookCard {
		t.Fatal("missing card")
	}
	write.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
