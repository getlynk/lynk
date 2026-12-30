package status

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

func TestInspect(t *testing.T) {
	now := time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC)
	f := settings.Files{Rev: "current", Data: map[string]string{
		"network.yaml":           "hub: main\nbackup: spare\n",
		"machines/main.yaml":     "always_on: true\n",
		"machines/spare.yaml":    "always_on: true\n",
		"machines/portable.yaml": "always_on: false\n",
		"sites/shop.yaml":        "on: main\nbackup:\n  to: spare\n",
		"sites/stopped.yaml":     "on: main\nstopped: 2030-01-01T12:00:00Z\n",
		"crons/copy.yaml":        "on: main\n",
		"hooks/build.yaml":       "on: main\nid: current\n",
		"runners/check.yaml":     "repo: house/shop\n",
		"tasks/draft.yaml":       "kind: text\n",
		"tasks/draft.md":         "Draft",
	}}
	look := func(parts string) node.Look {
		l := node.Look{Version: "v1", Rev: "current"}
		if err := json.Unmarshal([]byte(parts), &l.Parts); err != nil {
			t.Fatal(err)
		}
		return l
	}
	for _, tc := range []struct{ name, parts, want string }{
		{"older peer", "{}", ""},
		{"sleeping and stopped", `{"sites":{"stopped":{"state":"failed"}},"watched":[{"name":"queue","hidden":true}],"hooks":{"build":{"hook":"old","problem":"stale"}}}`, ""},
		{"machine", `{"machine":{"disk":100,"disk_free":2,"problems":[{"what":"disk"},{"what":"reach portable"},{"what":"Docker engine","fix":true}]},"watched":[{"name":"queue"}],"projects":{"shop":{"behind":2,"ahead":1}}}`, "disk_full service_down doctor project_conflict"},
		{"disk", `{"machine":{"disk":100,"disk_free":2,"problems":[{"what":"disk"},{"what":"temporary folder"},{"what":"disk /data"}]},"disk":{"disks":[{"mount":"/","level":"emergency"},{"mount":"/tmp","level":"emergency"},{"mount":"/data","level":"tight"}],"growth":{"days_left":6.5}},"agents":[{"key":"disk/main/home","thread":"test","finished":true,"do":"tell"},{"key":"disk/main/tmp","thread":"test2","finished":true,"do":"tell"}]}`, "disk_full disk_tmp_full disk_regrowth disk_tight"},
		{"pool growth warning", `{"disk":{"disks":[{"mount":"/","level":"fine","growth":{"days_left":30}},{"mount":"/data","level":"fine","growth":{"days_left":10}}]}}`, "disk_regrowth"},
		{"pool growth fine", `{"disk":{"disks":[{"mount":"/","level":"fine","growth":{"days_left":30}},{"mount":"/data","level":"fine","growth":{"days_left":20}}]}}`, ""},
		{"temporary pressure", `{"machine":{"problems":[{"what":"disk"}]},"disk":{"disks":[{"mount":"/tmp","level":"tight"}],"growth":{"days_left":7}}}`, "disk_tight"},
		{"hub conflict", `{"machine":{"problems":[{"what":"hub conflict"},{"what":"hub paused"}]},"move_problem":"in progress"}`, "hub_conflict"},
		{"paused", `{"machine":{"problems":[{"what":"hub paused"}]}}`, "hub_paused"},
		{"move", `{"move_problem":"waiting","machine":{"problems":[{"what":"hub move"}]}}`, "hub_move"},
		{"backup", `{"backup":{"last":"2030-01-01T100000.000000000Z"}}`, "hub_backup"},
		{"restore", `{"sites":{"shop":{"state":"waiting","undo":true,"disk_error":true}}}`, "restore_interrupted"},
		{"switch", `{"sites":{"shop":{"state":"waiting","text":"Waiting for the hub to finish a switch"}}}`, "site_move"},
		{"site", `{"sites":{"shop":{"state":"unhealthy","backup_failed":true,"cert":"2030-01-03T12:00:00Z"}}}`, "certificate site_backup site_problem"},
		{"overdue", `{"sites":{"shop":{"next_backup":"2030-01-01T12:00:00Z"}},"crons":{"copy":{"next":"2030-01-01T12:00:00Z"}}}`, "site_backup cron_missed"},
		{"site keys", `{"sites":{"shop":{"state":"live","keys":[{"name":"A","need":"required"},{"name":"B","need":"wanted"}]}}}`, "keys_missing"},
		{"task", `{"tasks":[{"task":"draft","status":"question","machine":"main"},{"task":"gone","status":"failed"}]}`, "task_problem"},
		{"task since answered", `{"tasks":[{"task":"draft","status":"done"},{"task":"draft","status":"failed"}]}`, ""},
		{"runs", `{"crons":{"copy":{"last":[{"exit":1}]}},"hooks":{"build":{"hook":"current","problem":"stopped"}},"work":[{"key":"check","status":"unconfirmed","machine":"main"}],"runners":{"states":{"check":{"problem":"not ready"}},"runs":[{"runner":"check","state":"failed"}]}}`, "cron_failed hook_failed runner_problem work_problem"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			looks := map[string]node.Look{"main": look(tc.parts), "spare": look("{}"), "portable": {Away: true}}
			report := Inspect(f, looks, now)
			var codes []string
			for _, x := range report.Fixes {
				if cli.Codes[x.Code] == "" || !strings.HasPrefix(x.Command, "lynk ") || (strings.Contains(x.Command, "--undo") || strings.Contains(x.Command, "--force")) && !x.Ask {
					t.Fatal(x)
				}
				if tc.name == "disk" && (x.Code == "disk_full" || x.Code == "disk_tmp_full") {
					wantKey := "disk/main/home"
					if x.Code == "disk_tmp_full" {
						wantKey = "disk/main/tmp"
					}
					if x.Key != wantKey || x.Agent != "looked" || x.Send != "lynk disk fix main" {
						t.Fatal(x)
					}
				}
				codes = append(codes, x.Code)
			}
			if len(report.Next) > 3 {
				t.Fatal(report.Next)
			}
			if !slices.Equal(codes, strings.Fields(tc.want)) {
				t.Fatalf("want %s, got %+v", tc.want, report.Fixes)
			}
		})
	}
	f.Data["sites/garden.yaml"] = "on: main\ndata:\n  - host: /srv/data\n    inside: /data\n"
	f.Data["sites/pond.yaml"] = f.Data["sites/garden.yaml"]
	f.Data["sites/well.yaml"] = f.Data["sites/garden.yaml"]
	tips := Inspect(f, map[string]node.Look{"main": look(`{"sites":{"garden":{},"pond":{},"well":{}}}`), "spare": look("{}")}, now)
	if len(tips.Next) != 3 || len(tips.Fixes) != 0 || tips.Next[0].Command != "lynk site backup garden --to MACHINE" {
		t.Fatal(tips)
	}
	old := look(`{"sites":{"shop":{"state":"failed"}},"work":[{"key":"check","status":"failed"}]}`)
	old.Away = true
	looks := map[string]node.Look{"main": old, "spare": look("{}")}
	if fixes := Inspect(f, looks, now).Fixes; len(fixes) != 1 || fixes[0].Code != "machine_away" {
		t.Fatal(fixes)
	}
	looks["main"] = node.Look{Version: "v2", Rev: "current"}
	looks["spare"] = node.Look{Version: "v1", Rev: "old"}
	if fixes := Inspect(f, looks, now).Fixes; len(fixes) != 2 || fixes[0].Code != "versions_apart" || !fixes[0].Ask || fixes[1].Code != "settings_behind" {
		t.Fatal(fixes)
	}
	f.Data["network.yaml"] = "hub: main\n"
	if fixes := Inspect(f, looks, now).Fixes; len(fixes) != 3 || fixes[0].Code != "hub_backup_missing" {
		t.Fatal(fixes)
	}
	// One machine is a whole network: that nothing is backed up is said first, and is no fault.
	one := settings.Files{Rev: "current", Data: map[string]string{"network.yaml": "hub: main\n", "machines/main.yaml": "always_on: true\nhost: main.example.test\n"}}
	if r := Inspect(one, map[string]node.Look{"main": look("{}")}, now); len(r.Fixes) != 0 || len(r.Next) == 0 || !strings.HasSuffix(r.Next[0].Command, " join main.example.test") || !r.Next[0].Ask {
		t.Fatal(r)
	}
}
