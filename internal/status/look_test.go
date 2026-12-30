package status

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

func TestLook(t *testing.T) {
	f := settings.Files{Data: map[string]string{
		"network.yaml":       "hub: main\n",
		"machines/main.yaml": "always_on: true\nhost: main.example\n",
		"machines/bag.yaml":  "host: bag.example\n",
		"sites/shop.yaml":    "on: main\nport: 8501\nversion: 2\n",
		"sites/gone.yaml":    "on: bag\nport: 8502\n",
		"crons/copy.yaml":    "on: main\nwhen: 0 1 * * *\n",
		"hooks/build.yaml":   "on: main\nid: new\n",
	}}
	look := func(parts string) (l node.Look) {
		if err := json.Unmarshal([]byte(parts), &l.Parts); err != nil {
			t.Fatal(err)
		}
		return l
	}
	server := `{"name":"web","kind":"dev","ports":[3000]}`
	bag := look(`{"servers":{"running":[` + server + `]}}`)
	bag.Away = true
	l := looker{f, map[string]node.Look{"bag": bag, "main": look(`{"machine":{"mem_free":2000000000},
"sites":{"shop":{"state":"live","versions":[{"n":1},{"n":2,"by":"main"}]}},
"crons":{"copy":{"last":[{"id":"a","exit":1,"why":"timed out","tail":"private output"}]}},
"hooks":{"build":{"hook":"old","problem":"of an older hook"}},
"servers":{"running":[` + server + `,{"name":"lynk","note":"protected"}],"stopped":[{"name":"api"}]},
"work":[{"key":"fix/1","status":"unconfirmed","machine":"main"}]}`)}, time.Now()}
	for _, tc := range []struct{ noun, name, state, has, not string }{
		{"status", "", "Needs a look", `"noun":"cron","name":"copy","command":"lynk cron show copy"`, ""},
		{"site", "", "All good", `"text":"bag (away), private"`, ""},
		{"site", "shop", "Live", `"title":"Version 2","text":"main","state":"Live"`, ""},
		{"cron", "", "Needs a look", `"state":"Failed"`, ""},
		{"cron", "copy", "Failed", "timed out, took 0s", "private output"},
		{"hook", "build", "No report", "main", "older hook"},
		{"server", "", "All good", `"title":"api","text":"main","state":"Stopped"`, "lynk"},
		{"server", "bag/web", "Away", "bag (away), dev, 3000", ""},
		{"server", "api", "Stopped", "main", ""},
		{"work", "fix/1", "Needs a look", "#work:fix/1", ""},
	} {
		v, err := l.view(tc.noun, tc.name)
		b, _ := json.Marshal(v.Sections)
		if text := string(b) + v.Link; err != nil || v.State != tc.state || !strings.Contains(text, tc.has) || tc.not != "" && strings.Contains(string(b), tc.not) {
			t.Error(tc.noun, tc.name, v.State, text, err)
		}
	}
	for _, name := range []string{"web", "none"} { // on two machines, and on none
		if _, err := l.view("server", name); err == nil {
			t.Error("chose", name)
		}
	}
}
