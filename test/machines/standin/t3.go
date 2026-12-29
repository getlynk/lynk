//go:build linux

package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/websocket"
	_ "modernc.org/sqlite"
)

const t3Port = 3773
const schema = `CREATE TABLE IF NOT EXISTS projection_projects (project_id TEXT PRIMARY KEY, title TEXT NOT NULL, workspace_root TEXT NOT NULL, scripts_json TEXT NOT NULL, deleted_at TEXT, auto_pull INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS peer_environment_links (environment_id TEXT PRIMARY KEY, label TEXT, expires_at TEXT NOT NULL, fenced INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS orchestration_v2_projection_threads (thread_id TEXT PRIMARY KEY, project_id TEXT NOT NULL, title TEXT NOT NULL, archived_at TEXT, deleted_at TEXT, payload_json TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS orchestration_v2_projection_runs (run_id TEXT PRIMARY KEY, thread_id TEXT NOT NULL, status TEXT NOT NULL, requested_at TEXT NOT NULL);`

func t3Data(file string) string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".t3/userdata", file)
}
func t3DB() (*sql.DB, error) {
	return sql.Open("sqlite", "file:"+t3Data("statev2.sqlite")+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
}

func t3(args []string) int {
	has := func(words ...string) bool { return len(args) >= len(words) && slices.Equal(args[:len(words)], words) }
	option := func(name string) string {
		if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	last := ""
	if len(args) > 0 {
		last = args[len(args)-1]
	}
	switch {
	case has("--version"):
		fmt.Println("t3 v0.1.18")
		return 0
	case has("serve"):
		must(t3Serve())
		return 0
	case has("service", "install"):
		return t3Service()
	}
	db, err := t3DB()
	if err != nil {
		return fail("%s", err)
	}
	defer db.Close()
	run := exec.Command
	exec := func(q string, a ...any) int {
		if _, err := db.Exec(q, a...); err != nil {
			return fail("T3 Code is not running: %s", err)
		}
		return 0
	}
	print := func(v any) int { b, _ := json.Marshal(v); fmt.Println(string(b)); return 0 }
	switch {
	case has("usage", "limits"): // the agent is signed in when this file is there
		accounts := []any{}
		if _, err := os.Stat(t3Data("signed-in")); err == nil {
			accounts = append(accounts, map[string]any{"driver": "codex"})
		}
		return print(map[string]any{"accounts": accounts})
	case has("auth", "session", "issue"):
		fmt.Println("standin-session")
		return 0
	case has("mcp", "url"): // without `t3 up`, T3 is only on this machine
		return print(map[string]any{"url": fmt.Sprintf("http://127.0.0.1:%d/mcp", t3Port), "connect": false})
	case has("auth", "pairing", "create"):
		return print(map[string]any{"id": rand.Text(), "credential": "standin-" + rand.Text()})
	case has("environment", "link"):
		b, _ := io.ReadAll(os.Stdin)
		a := strings.Fields(string(b))
		if len(a) != 2 {
			return fail("expected <url> <pairing-code>")
		}
		u, err := url.Parse(a[0])
		if err != nil {
			return fail("bad url")
		}
		var id string
		if err := call(&http.Client{Timeout: 10 * time.Second}, u.Scheme+"://"+u.Host+"/api/pair", a[1], &id); err != nil {
			return fail("could not reach %s: %s", u.Host, err)
		}
		return exec("INSERT OR REPLACE INTO peer_environment_links VALUES (?,?,?,0)", id, u.Hostname(), time.Now().AddDate(1, 0, 0).UTC().Format(time.RFC3339))
	case has("project", "add"):
		return exec("INSERT INTO projection_projects(project_id,title,workspace_root,scripts_json) VALUES (?,?,?,'[]')", rand.Text(), option("--title"), last)
	case has("project", "remove"):
		if !slices.Contains(args, "--force") { // the real one asks for it as soon as there is a thread
			return fail("Project is not empty. Pass --force to remove it and its threads.")
		}
		return exec("UPDATE projection_projects SET deleted_at='now' WHERE workspace_root=?", last)
	case has("thread", "start"):
		_, _ = io.Copy(io.Discard, os.Stdin)
		if slices.Contains(args, "--local") { // 0.1.18 does not know it yet
			return fail("Unrecognized flag: --local in command t3 thread start")
		}
		id, tree := rand.Text(), any(nil)
		if base := option("--worktree"); base != "" { // this agent leaves a commit at once, and is done
			dir := args[len(args)-2]
			path := filepath.Join(filepath.Dir(t3Data("")), "worktrees", id)
			tree = path
			if out, err := run("git", "-C", dir, "worktree", "add", "-q", "--detach", path, base).CombinedOutput(); err != nil {
				return fail("git: %s", out)
			}
			if err := os.WriteFile(filepath.Join(path, id+".txt"), []byte(option("--title")+"\n"), 0o644); err != nil {
				return fail("write result: %s", err)
			}
			for _, a := range [][]string{{"-C", path, "add", id + ".txt"},
				{"-C", path, "-c", "user.name=Agent", "-c", "user.email=agent@example.com", "commit", "-q", "-m", "What " + option("--title") + " asked for"}} {
				if out, err := run("git", a...).CombinedOutput(); err != nil {
					return fail("git: %s", out)
				}
			}
			if code := exec("INSERT INTO orchestration_v2_projection_runs VALUES (?,?,'completed',?)", rand.Text(), id, time.Now().UTC().Format(time.RFC3339)); code != 0 {
				return code
			}
		}
		payload, _ := json.Marshal(map[string]any{"worktreePath": tree})
		if code := exec("INSERT INTO orchestration_v2_projection_threads(thread_id,project_id,title,payload_json) VALUES (?,'',?,?)", id, option("--title"), string(payload)); code != 0 {
			return code
		}
		return print(map[string]any{"threadId": id, "worktreePath": tree})
	case has("thread", "send"), has("thread", "settle"):
		_, _ = io.Copy(io.Discard, os.Stdin)
		return 0
	}
	return fail("unknown command: t3 %s", strings.Join(args, " "))
}

func t3Service() int {
	home, _ := os.UserHomeDir()
	program, _ := os.Executable()
	unit := "[Unit]\nDescription=T3 Code\n[Service]\nExecStart=" + program + " serve\nRestart=always\n[Install]\nWantedBy=default.target\n"
	path := filepath.Join(home, ".config/systemd/user/t3code.service")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(unit), 0o644); err != nil {
		return fail("%s", err)
	}
	for _, a := range [][]string{{"daemon-reload"}, {"enable", "--now", "t3code.service"}} {
		if out, err := exec.Command("systemctl", append([]string{"--user"}, a...)...).CombinedOutput(); err != nil {
			return fail("could not start the service: %s", out)
		}
	}
	for range 50 { // the real one waits until it answers
		if _, err := os.Stat(t3Data("server-runtime.json")); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	fmt.Println("T3 Code runs in the background")
	return 0
}

func t3Serve() error {
	if err := os.MkdirAll(t3Data(""), 0o700); err != nil {
		return err
	}
	db, err := t3DB()
	if err != nil {
		return err
	}
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	b, _ := os.ReadFile(t3Data("environment-id"))
	if len(b) == 0 {
		b = []byte(rand.Text())
		if err := os.WriteFile(t3Data("environment-id"), b, 0o600); err != nil {
			return err
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "T3 Code") })
	mux.HandleFunc("POST /api/pair", func(w http.ResponseWriter, _ *http.Request) { reply(w, string(b)) })
	mux.HandleFunc("POST /api/projects/mutate", func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			ProjectID string
			Title     *string
			AutoPull  *bool
			Scripts   *json.RawMessage
		}
		if r.Header.Get("Authorization") != "Bearer standin-session" || json.NewDecoder(r.Body).Decode(&p) != nil {
			http.Error(w, "unauthorized", 401)
			return
		}
		var scripts *string
		if p.Scripts != nil {
			s := string(*p.Scripts)
			scripts = &s
		}
		if _, err := db.Exec("UPDATE projection_projects SET title=coalesce(?,title), auto_pull=coalesce(?,auto_pull), scripts_json=coalesce(?,scripts_json) WHERE project_id=?", p.Title, p.AutoPull, scripts, p.ProjectID); err != nil {
			http.Error(w, err.Error(), 500)
		}
	})
	mux.Handle("/ws", websocket.Handler(func(c *websocket.Conn) {
		var in struct{ ID string }
		for websocket.JSON.Receive(c, &in) == nil {
			_ = websocket.JSON.Send(c, map[string]any{"_tag": "Exit", "requestId": in.ID, "exit": map[string]any{"_tag": "Success"}})
		}
	}))
	if err := save(t3Data("server-runtime.json"), map[string]any{"origin": fmt.Sprintf("http://127.0.0.1:%d", t3Port), "port": t3Port, "serverVersion": "0.1.18", "pid": os.Getpid()}); err != nil {
		return err
	}
	return http.ListenAndServe(fmt.Sprintf("127.0.0.1:%d", t3Port), mux)
}
