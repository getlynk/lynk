package t3

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/testnet"
	"golang.org/x/net/websocket"
)

func fixture(t *testing.T) (*node.Node, *sql.DB) {
	n := &node.Node{Home: t.TempDir()}
	if e := os.MkdirAll(data(n, ""), 0700); e != nil {
		t.Fatal(e)
	}
	db, e := sql.Open("sqlite", data(n, "statev2.sqlite"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	_, e = db.Exec(`create table projection_projects(project_id,title,workspace_root,scripts_json,auto_pull,deleted_at);
insert into projection_projects values ('p','Shop','/shop','[{"id":"other","command":"test","runOnWorktreeCreate":true}]',0,null);
create table orchestration_v2_projection_threads(thread_id,title,payload_json,project_id,archived_at,deleted_at);
insert into orchestration_v2_projection_threads values ('1','work','{"worktreePath":"/tree"}','p',null,null),('2','child','{"worktreePath":"/tree","settledOverride":"settled","settledAt":"now","lineage":{"relationshipToParent":"subagent"}}','p',null,null);
create table orchestration_v2_projection_subagents(thread_id,status,completed_at);
create table orchestration_v2_projection_runs(thread_id,status,requested_at,completed_at);
insert into orchestration_v2_projection_runs(thread_id,status,requested_at) values ('1','running','2026-01-02T03:04:05Z'),('2','waiting','2026-01-02T03:04:05Z');`)
	if e != nil {
		t.Fatal(e)
	}
	return n, db
}

func TestRead(t *testing.T) {
	n, db := fixture(t)
	ctx := t.Context()
	for dir, want := range map[string]bool{"/shop": true, "/shop/src": true, "/shopping": false} {
		if got, err := InProject(ctx, n, dir); err != nil || got != want {
			t.Fatal(dir, got, err)
		}
	}
	if r, e := Threads(ctx, n); e != nil || len(r) != 1 || r[0].ID != "1" || r[0].Dir != "/tree" {
		t.Fatal(r, e)
	}
	if w, e := Worktrees(ctx, n); e != nil || !w["/tree"] {
		t.Fatal(w, e)
	}
	// A finished subagent without a folder of its own worked in the one of its first thread.
	if _, e := db.Exec(`insert into ` + threads + ` values ('3','','{"worktreePath":"/other"}','p',null,null),('4','','{"worktreePath":null,"lineage":{"rootThreadId":"3"}}','p',null,null);
insert into ` + runs + ` values ('4','completed','2026-01-02T05:00:00.5Z',null)`); e != nil {
		t.Fatal(e)
	}
	for hour, want := range map[int]string{4: "/other /tree", 6: "/tree"} {
		got, e := Used(ctx, n, time.Date(2026, 1, 2, hour, 0, 0, 0, time.UTC))
		slices.Sort(got)
		if e != nil || strings.Join(slices.Compact(got), " ") != want {
			t.Fatal(hour, got, e)
		}
	}
	if x, e := First(ctx, n, "4"); e != nil || x.ID != "3" || !strings.HasSuffix(x.Link, "/3") {
		t.Fatal(x, e)
	}
	// What belongs to a thread goes when it is finished, but not while a subagent still works for it.
	finished := func(id string, want bool) {
		t.Helper()
		if at, e := Finished(ctx, n, id); e != nil || at.IsZero() == want {
			t.Fatal(at, e)
		}
	}
	finished("3", false)
	finished("nobody knows it", false)
	for _, change := range []string{`archived_at='2026-01-02T05:00:00.5Z'`, `archived_at=null, payload_json='{"worktreePath":"/other","settledOverride":"settled","settledAt":"2026-01-02T05:00:00.5Z"}'`} {
		if _, e := db.Exec("update " + threads + " set " + change + " where thread_id='3'"); e != nil {
			t.Fatal(e)
		}
		finished("3", true)
	}
	if _, e := db.Exec("update " + runs + " set status='running' where thread_id='4'"); e != nil {
		t.Fatal(e)
	}
	finished("3", false)
	if state, tree, e := LatestRun(ctx, n, "1"); e != nil || state != "running" || tree != "/tree" {
		t.Fatal(state, tree, e)
	}
	if _, e := db.Exec("insert into " + runs + " values ('1','completed','2026-01-03T03:04:05Z',null)"); e != nil {
		t.Fatal(e)
	}
	if state, _, e := LatestRun(ctx, n, "1"); e != nil || state != "completed" {
		t.Fatal(state, e)
	}
	if _, e := db.Exec("alter table " + threads + " rename column payload_json to moved"); e != nil {
		t.Fatal(e)
	}
	if w, e := Worktrees(ctx, n); w != nil || e != ErrChanged {
		t.Fatal(w, e)
	}
}

// A thread whose work is merged is finished, but not one where the work goes on.
func TestMerged(t *testing.T) {
	n, db := fixture(t)
	merged, closed := `{"snapshot":{"state":"merged","mergedAt":"2026-01-02T05:00:00Z","closedAt":"2026-01-02T05:00:00Z"}}`, `{"snapshot":{"state":"closed","closedAt":"2026-01-02T04:00:00Z"}}`
	for i, c := range []struct{ pulls, more, sql, want string }{
		{pulls: merged + "," + closed, want: "05:00"},
		{pulls: merged, sql: `insert into ` + runs + ` values ('ID-sub','completed','2026-01-02T04:50:00Z','2026-01-02T05:10:00Z')`, want: "05:10"},
		{pulls: closed},
		{pulls: merged + `,{"snapshot":{"state":"open"}}`},
		{pulls: merged + `,{"snapshot":null}`},
		{pulls: ""},
		{pulls: merged, more: `,"settledOverride":"active"`},
		{pulls: merged, more: `,"unsettledAt":"2026-01-02T05:30:00Z"`},
		{pulls: merged, sql: `insert into ` + runs + ` values ('ID-sub','completed','2026-01-02T05:10:00Z','2026-01-02T05:20:00Z')`},
		{pulls: merged, sql: `insert into ` + runs + ` values ('ID-sub','running','2026-01-02T04:50:00Z',null)`},
		{pulls: merged, sql: `insert into ` + subagents + ` values ('ID','running',null)`},
	} {
		id := fmt.Sprint("m", i)
		if _, e := db.Exec(`insert into `+threads+` values (?,'',?,'p',null,null),(?,'',?,'p',null,null)`, id, `{"pullRequests":[`+c.pulls+`]`+c.more+`}`, id+"-sub", `{"lineage":{"rootThreadId":"`+id+`"}}`); e != nil {
			t.Fatal(e)
		}
		if _, e := db.Exec(strings.ReplaceAll(c.sql, "ID", id)); e != nil {
			t.Fatal(e)
		}
		at, e := Finished(t.Context(), n, id)
		if got := at.Format("15:04"); e != nil || got != c.want && !(at.IsZero() && c.want == "") {
			t.Error(c, got, e)
		}
	}
}

func TestClient(t *testing.T) {
	old := settleWait
	defer func() { settleWait = old }()
	settleWait = 10 * time.Millisecond
	n, _ := fixture(t)
	t.Setenv("PATH", t.TempDir())
	p := n.Home + "/.t3/runtime/versions/1/t3"
	if e := node.WriteFile(p, []byte(`#!/bin/sh
case "$1" in
auth) echo local-test ;;
thread)
 if [ "$2" = settle ]; then [ -e "$HOME/answered" ] && exit; echo > "$HOME/answered"; echo "Thread abc is still running." >&2; exit 1; fi
 case " $* " in *" --local "*) printf 'help\n\nERROR\n  Unrecognized flag: --local in command t3 thread start\n' >&2; exit 1 ;; esac
 read -r line; echo '{"threadId":"abc"}' ;;
esac
`)); e != nil {
		t.Fatal(e)
	}
	os.Chmod(p, 0700)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/projects/mutate", func(w http.ResponseWriter, r *http.Request) {
		var patch struct {
			Scripts  []script
			AutoPull bool
		}
		if json.NewDecoder(r.Body).Decode(&patch) != nil || len(patch.Scripts) != 2 || !patch.AutoPull || patch.Scripts[0]["command"] != "test" || patch.Scripts[1]["async"] != false || r.Header.Get("Authorization") == "" {
			t.Error("incorrect project settings")
		}
	})
	mux.Handle("/ws", websocket.Handler(func(c *websocket.Conn) {
		var req script
		if websocket.JSON.Receive(c, &req) != nil || req["tag"] != "server.updateSettings" {
			t.Error("incorrect settings request")
		}
		websocket.JSON.Send(c, script{"_tag": "Exit", "requestId": "1", "exit": script{"_tag": "Success"}})
	}))
	s := httptest.NewServer(mux)
	defer s.Close()
	u, _ := url.Parse(s.URL)
	port, _ := strconv.Atoi(u.Port())
	node.WriteJSON(data(n, "server-runtime.json"), runtimeInfo{Port: port})
	if e := saveProject(t.Context(), n, Project{Dir: "/shop", AutoPull: true, Setup: "lynk project ready"}, false); e != nil {
		t.Fatal(e)
	}
	if e := AddTools(t.Context(), n, "sample", []string{"sample"}); e != nil {
		t.Fatal(e)
	}
	if r, e := StartThread(t.Context(), n, Thread{Dir: "/shop", Prompt: "message\n", Notice: true}); e != nil || r.ID != "abc" {
		t.Fatal(e)
	}
	if r, e := StartThread(t.Context(), n, Thread{Dir: "/shop", Prompt: "message\n", Schema: "/shape"}); e != nil || r.ID != "abc" {
		t.Fatal("an older T3 must take a request with an answer shape too", e)
	}
}

func TestReciprocalLink(t *testing.T) {
	w := testnet.New(t, "one", "two")
	for _, n := range w.Node {
		if e := os.MkdirAll(data(n, ""), 0700); e != nil {
			t.Fatal(e)
		}
		db, e := sql.Open("sqlite", data(n, "statev2.sqlite"))
		if e != nil {
			t.Fatal(e)
		}
		_, e = db.Exec("create table peer_environment_links(environment_id,expires_at,fenced); insert into peer_environment_links values('other','2000-01-01T00:00:00.000Z',1)")
		db.Close()
		if e != nil {
			t.Fatal(e)
		}
		p := n.Home + "/.t3/bin/t3"
		if e = node.WriteFile(p, []byte(`#!/bin/sh
case "$1" in
mcp) echo '{"url":"https://example.invalid/mcp"}' ;;
auth) echo '{"credential":"synthetic"}' ;;
environment)
 [ "$*" = 'environment link --access full-access --from -' ] || exit 2
 read -r address code
 [ "$address" = https://example.invalid ] && [ "$code" = synthetic ] && touch "$HOME/linked"
 ;;
esac
`)); e != nil {
			t.Fatal(e)
		}
		if e = os.Chmod(p, 0700); e != nil {
			t.Fatal(e)
		}
	}
	w.Start("two", Register)
	if e := Link(t.Context(), w.Node["one"], "two"); e != nil {
		t.Fatal(e)
	}
	for _, n := range w.Node {
		if _, e := os.Stat(n.Home + "/linked"); e != nil {
			t.Fatal("missing reciprocal link")
		}
	}
}

func TestEnsureKeepsChoices(t *testing.T) {
	n, db := fixture(t)
	want := Project{Title: "renamed", Dir: "/shop", Setup: "new", AutoPull: true}
	if e := EnsureProject(t.Context(), n, want); e != nil {
		t.Fatal("should not update an existing custom setup", e)
	}
	if _, e := db.Exec("update projection_projects set auto_pull=1"); e != nil {
		t.Fatal(e)
	}
	p := n.Home + "/.t3/bin/t3"
	if e := node.WriteFile(p, []byte("#!/bin/sh\necho test\n")); e != nil {
		t.Fatal(e)
	}
	if e := os.Chmod(p, 0700); e != nil {
		t.Fatal(e)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var patch script
		if json.NewDecoder(r.Body).Decode(&patch) != nil || patch["autoPull"] != false || patch["title"] != nil || patch["scripts"] != nil {
			t.Error("changed personal choices")
		}
	}))
	defer s.Close()
	u, _ := url.Parse(s.URL)
	port, _ := strconv.Atoi(u.Port())
	if e := node.WriteJSON(data(n, "server-runtime.json"), runtimeInfo{Port: port}); e != nil {
		t.Fatal(e)
	}
	want.AutoPull = false
	if e := EnsureProject(t.Context(), n, want); e != nil {
		t.Fatal(e)
	}

	scripts := withoutSetup([]script{{"id": "lynk-ready", "command": "lynk project ready"}, {"id": "personal", "command": "lynk project ready"}, {"id": "lynk-ready", "command": "custom"}})
	if len(scripts) != 2 || scripts[0]["id"] != "personal" || scripts[1]["command"] != "custom" {
		t.Fatal("changed personal setup")
	}

	if e := os.Remove(p); e != nil {
		t.Fatal(e)
	}
	if _, e := db.Exec("update projection_projects set deleted_at='now'"); e != nil {
		t.Fatal(e)
	}
	t.Setenv("PATH", t.TempDir())
	if e := EnsureProject(t.Context(), n, Project{Dir: "/shop"}); e != nil {
		t.Fatal(e)
	}
}

func TestSlowUsage(t *testing.T) {
	probe, usage := probeWait, usageWait
	defer func() { probeWait, usageWait = probe, usage }()
	probeWait, usageWait = 30*time.Millisecond, 300*time.Millisecond
	n, _ := fixture(t)
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	if e = node.WriteJSON(data(n, "server-runtime.json"), runtimeInfo{Port: l.Addr().(*net.TCPAddr).Port, ServerVersion: "test"}); e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for _, name := range []string{"codex", "claude", "t3"} {
		body := "exit 1"
		if name == "t3" {
			body = `/bin/sleep 0.08
 echo '{"Accounts":[{"Driver":"codex"},{"Driver":"claude"}]}'`
		}
		path := dir + "/" + name
		if e = os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0700); e != nil {
			t.Fatal(e)
		}
	}
	st, e := Look(t.Context(), n)
	if e != nil || st.Agents["codex"] != "ready" {
		t.Fatal("lost slow usage")
	}
	if e = os.WriteFile(dir+"/t3", []byte("#!/bin/sh\nexec /bin/sleep 3\n"), 0700); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	st, e = Look(ctx, n)
	if e != nil || st.Agents["codex"] != "unknown" {
		t.Fatal("reported timeout as signed out")
	}
}

func TestTidy(t *testing.T) {
	n, db := fixture(t)
	desk, old, busy := n.Data("tasks", "desk"), n.Data("work", "aa", "source"), n.Data("work", "bb", "source")
	if _, e := db.Exec(`alter table projection_projects add column archived_at;
insert into projection_projects(project_id,workspace_root) values ('desk',?),('old',?),('busy',?),('own',?),('near',?);
insert into `+threads+` values ('b','','{}','busy',null,null);
insert into `+runs+`(thread_id,status,requested_at) values ('b','running','2026-01-02T03:04:05Z');`, desk, old, busy, n.Data("threads"), n.Data("work", "source")); e != nil {
		t.Fatal(e)
	}
	p := n.Home + "/.t3/bin/t3"
	if e := node.WriteFile(p, []byte("#!/bin/sh\necho test\n")); e != nil {
		t.Fatal(e)
	}
	if e := os.Chmod(p, 0700); e != nil {
		t.Fatal(e)
	}
	var got []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var patch script
		if json.NewDecoder(r.Body).Decode(&patch) != nil || patch["type"] != "project.update" || patch["archived"] != true {
			t.Error("more than archiving", patch)
		}
		got = append(got, patch["projectId"].(string))
	}))
	defer s.Close()
	u, _ := url.Parse(s.URL)
	port, _ := strconv.Atoi(u.Port())
	if e := node.WriteJSON(data(n, "server-runtime.json"), runtimeInfo{Port: port}); e != nil {
		t.Fatal(e)
	}
	if e := tidy(t.Context(), n); e != nil {
		t.Fatal(e)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"desk", "old"}) {
		t.Fatal(got)
	}
}

func TestInside(t *testing.T) {
	n, db := fixture(t)
	add := func(id, tree, root, status string, deleted any) {
		t.Helper()
		payload := script{"lineage": script{}}
		if tree != "" {
			payload["worktreePath"] = tree
		}
		if root != "" {
			payload["lineage"] = script{"rootThreadId": root, "relationshipToParent": "subagent"}
		}
		b, _ := json.Marshal(payload)
		if _, e := db.Exec("delete from "+runs+" where thread_id=?1; delete from "+threads+" where thread_id=?1; insert into "+threads+" values (?1,'',?2,'p',null,?3); insert into "+runs+"(thread_id,status,requested_at) values (?1,?4,'2026-01-02T03:04:05Z')", id, string(b), deleted, status); e != nil {
			t.Fatal(e)
		}
	}
	check := func(why string, busy bool, ids ...string) {
		t.Helper()
		got, b, e := Inside(t.Context(), n, "/work/a")
		var have []string
		for _, r := range got {
			have = append(have, r.ID)
		}
		if e != nil || b != busy || !slices.Equal(have, ids) {
			t.Fatal(why, have, b, e)
		}
	}
	add("in", "/work/a/tree", "", "completed", nil)
	add("near", "/work/ab", "", "running", nil)
	check("a folder with a similar name", false, "in")
	add("child", "/work/a/tree", "near", "running", nil)
	check("a subagent of a thread elsewhere", true, "in")
	add("child", "", "in", "running", nil)
	add("in", "/work/a/tree", "", "completed", "now")
	check("a subagent whose first thread was deleted", true)
	add("child", "", "in", "completed", nil)
	check("nobody works", false)
}
