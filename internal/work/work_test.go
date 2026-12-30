package work

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/hook"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/t3"
	"github.com/getlynk/lynk/internal/testnet"
	"golang.org/x/net/websocket"
)

const prompt = "Make a small change in the test checkout."

// The test executable doubles as t3. Real Git worktrees, disposable T3 projections.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "t3" {
		if err := standIn(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func standIn(args []string) error {
	home := os.Getenv("HOME")
	db, err := sql.Open("sqlite", filepath.Join(home, ".t3/userdata/statev2.sqlite"))
	if err != nil {
		return err
	}
	defer db.Close()
	dir := args[len(args)-1]
	switch strings.Join(args[:2], " ") {
	case "project add":
		_, err = db.Exec("INSERT INTO projection_projects VALUES(?,?,?,'[]',0,NULL,NULL,'{\"instanceId\":\"claudeAgent\",\"model\":\"sample\"}')", dir, args[3], dir)
	case "project remove":
		var threads int
		if err = db.QueryRow("SELECT count(*) FROM orchestration_v2_projection_threads WHERE project_id=?", dir).Scan(&threads); err != nil {
			return err
		}
		if threads > 0 && !slices.Contains(args, "--force") {
			return errors.New("\nERROR\n  Project is not empty. Pass --force to remove it and its threads.\n{\n}")
		}
		_, err = db.Exec("DELETE FROM projection_projects WHERE workspace_root=?", dir)
	case "auth session":
		fmt.Print("token")
	case "thread start":
		b, e := io.ReadAll(os.Stdin)
		if e != nil || string(b) != prompt {
			return errors.New("wrong prompt")
		}
		dir = args[len(args)-2]
		id := store.NewID()
		tree := filepath.Join(home, "trees", id)
		base := args[slices.Index(args, "--worktree")+1]
		if err := exec.Command("git", "-C", dir, "worktree", "add", "-q", "--detach", tree, base).Run(); err != nil {
			return err
		}
		payload, _ := json.Marshal(map[string]string{"worktreePath": tree})
		if _, err = db.Exec("INSERT INTO orchestration_v2_projection_threads VALUES(?,?,?,NULL)", id, dir, string(payload)); err != nil {
			return err
		}
		if _, err = db.Exec("INSERT INTO orchestration_v2_projection_runs VALUES(?,'running',1)", id); err != nil {
			return err
		}
		if slices.Contains(args, "unanswered") {
			f, err := os.OpenFile(filepath.Join(home, "lost"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err == nil {
				f.Close()
				return errors.New("reply lost")
			}
		}
		err = json.NewEncoder(os.Stdout).Encode(map[string]string{"threadId": id, "worktreePath": tree})
	default:
		return errors.New("unexpected T3 command")
	}
	return err
}

type world struct {
	*testnet.Net
	h        *hub
	db       *sql.DB
	repo     string
	lost     atomic.Bool // the machine started it, its answer did not arrive
	cut      atomic.Bool // the start did not reach the machine
	messages chan hook.Delivery
	later    atomic.Bool
}

// t3 stands in for the calls of T3's own app: a thread in a folder of any repository, and deleting one thread.
func (w *world) t3(c *websocket.Conn) {
	var q struct {
		Tag     string
		Payload struct {
			Type, CommandID, ProjectID, ThreadID, Title string
			ModelSelection                              map[string]string
			WorkspaceStrategy                           struct{ Type, WorktreePath string }
			InitialMessage                              struct{ Text string }
		}
	}
	if websocket.JSON.Receive(c, &q) != nil {
		return
	}
	p, value := q.Payload, any(nil)
	switch q.Tag {
	case "orchestration.launchThread":
		tree := p.WorkspaceStrategy.WorktreePath
		if p.InitialMessage.Text != prompt || p.WorkspaceStrategy.Type != "existing_worktree" || p.ProjectID != w.Node["two"].Data("threads") || p.ModelSelection["model"] == "" || p.CommandID == "" {
			w.T.Errorf("wrong launch: %+v", p)
		}
		id := store.NewID()
		payload, _ := json.Marshal(map[string]string{"worktreePath": tree})
		if _, err := w.db.Exec("INSERT INTO orchestration_v2_projection_threads VALUES(?,?,?,NULL)", id, p.ProjectID, string(payload)); err != nil {
			w.T.Error(err)
		}
		if _, err := w.db.Exec("INSERT INTO orchestration_v2_projection_runs VALUES(?,'running',1)", id); err != nil {
			w.T.Error(err)
		}
		if p.Title == "silent" {
			return
		}
		if p.Title == "late" { // T3 took it and has not started it yet
			_, _ = w.db.Exec("DELETE FROM orchestration_v2_projection_threads WHERE thread_id=?", id)
			_ = websocket.JSON.Send(c, map[string]any{"_tag": "Exit", "requestId": "1", "exit": map[string]any{"_tag": "Failure", "cause": []any{map[string]string{"_tag": "Die", "defect": prompt}}}})
			return
		}
		value = map[string]any{"threadId": id, "projection": map[string]any{"thread": map[string]string{"worktreePath": tree}}}
	case "orchestration.dispatchCommand":
		if p.Type != "thread.delete" {
			w.T.Error(p.Type)
		}
		if _, err := w.db.Exec("UPDATE orchestration_v2_projection_threads SET deleted_at='now' WHERE thread_id=?", p.ThreadID); err != nil {
			w.T.Error(err)
		}
	}
	_ = websocket.JSON.Send(c, map[string]any{"_tag": "Exit", "requestId": "1", "exit": map[string]any{"_tag": "Success", "value": value}})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, b)
	}
	return strings.TrimSpace(string(b))
}

func setup(t *testing.T, limit int) *world {
	t.Helper()
	// The stand-in exits after each call. Skip the race detector's exit delay in those children.
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	w := &world{Net: testnet.New(t, "one", "two", "old"), messages: make(chan hook.Delivery, 8)}
	s, err := store.Open(w.Node["one"].Data("artifacts"))
	must(t, err)
	t.Cleanup(func() { s.Close() })
	exe, err := os.Executable()
	must(t, err)
	for name, n := range w.Node {
		bin := filepath.Join(n.Home, ".t3/bin")
		must(t, os.MkdirAll(bin, 0700))
		must(t, os.Symlink(exe, filepath.Join(bin, "t3")))
		dir := filepath.Join(n.Home, ".t3/userdata")
		must(t, os.MkdirAll(dir, 0700))
		db, err := sql.Open("sqlite", filepath.Join(dir, "statev2.sqlite"))
		must(t, err)
		t.Cleanup(func() { db.Close() })
		_, err = db.Exec(`CREATE TABLE projection_projects(project_id,title,workspace_root,scripts_json,auto_pull,deleted_at,archived_at,default_model_selection_json);
CREATE TABLE orchestration_v2_projection_threads(thread_id,project_id,payload_json,deleted_at);
CREATE TABLE orchestration_v2_projection_runs(thread_id,status,requested_at);`)
		must(t, err)
		if name == "two" {
			w.db = db
			s := httptest.NewServer(websocket.Handler(w.t3))
			t.Cleanup(s.Close)
			port, err := strconv.Atoi(s.URL[strings.LastIndex(s.URL, ":")+1:])
			must(t, err)
			must(t, node.WriteJSON(filepath.Join(dir, "server-runtime.json"), map[string]int{"port": port}))
		}
	}
	w.repo = filepath.Join(w.Node["two"].Home, "code/shop")
	must(t, os.MkdirAll(w.repo, 0700))
	runGit(t, w.repo, "init", "-q", "-b", "main")
	runGit(t, w.repo, "commit", "-qm", "base", "--allow-empty")
	must(t, node.WriteFile(filepath.Join(w.repo, ".env"), []byte("test")))
	facts := func(d *node.Daemon, cores int) {
		must(t, d.Tell("machine", machine.Facts{Cores: cores, T3: t3.Status{Running: true}}))
		must(t, d.Tell("projects", project.Projects{"shop": {Dir: w.repo}}))
	}
	one := w.Start("one", func(d *node.Daemon) {
		facts(d, 1)
		Start(d, s)
		w.h = &hub{Daemon: d, db: s}
		d.Mux.HandleFunc("POST /hook/send", func(rw http.ResponseWriter, r *http.Request) {
			if w.later.Load() {
				http.Error(rw, "later", 503)
				return
			}
			var msg hook.Delivery
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
				t.Error(err)
			}
			w.messages <- msg
		})
	})
	_, err = one.Save(t.Context(), "one", "test", func(f settings.Files) (map[string]string, error) {
		cfg := f.Network()
		cfg.Agents.WorkADay = limit
		return map[string]string{"network.yaml": settings.Encode(cfg), "projects/shop.yaml": "repo: sample/shop\n",
			"hooks/done.yaml": settings.Encode(settings.Hook{ID: "test-hook", On: "one", Verify: "url", Command: "true"}),
			"hooks/done.md":   "Tell the review agent what happened when a test ends so that it can check all the changes."}, nil
	})
	must(t, err)
	two := w.Start("two", func(d *node.Daemon) {
		facts(d, 16)
		must(t, d.Tell(takesWork, true))
		local := worker{Node: d.Node}
		d.Mux.HandleFunc("POST /work/local/{action}", func(rw http.ResponseWriter, r *http.Request) {
			if r.PathValue("action") == "start" && w.cut.Load() {
				http.Error(rw, "restarting", 502)
				return
			}
			if r.PathValue("action") == "start" && w.lost.Load() {
				local.serve(httptest.NewRecorder(), r)
				http.Error(rw, "lost answer", 502)
				return
			}
			local.serve(rw, r)
		})
	})
	w.Start("old", func(d *node.Daemon) { facts(d, 64) }) // a LYNK from before work, and the best machine otherwise
	w.Wait("settings and reports", func() bool {
		looks := one.Looks()
		_, ok := looks["two"].Parts["machine"]
		_, old := looks["old"].Parts["machine"]
		return ok && old && one.Settings().Rev == two.Settings().Rev
	})
	t.Setenv("LYNK_HOME", two.Home)
	return w
}

func (w *world) call(code int, args ...string) map[string]any {
	t := w.T
	t.Helper()
	var out, log bytes.Buffer
	got := cli.Commands(Commands()).Main(t.Context(), append([]string{"work", "--json"}, args...), strings.NewReader(prompt), &out, &log)
	var result map[string]any
	if got != code || json.Unmarshal(out.Bytes(), &result) != nil || strings.Contains(out.String(), prompt) {
		t.Fatalf("%v: exit %d %s", args, got, out.String())
	}
	if args[0] == "retry" && !strings.Contains(log.String(), "two") {
		t.Fatal("missing warning")
	}
	return result
}

func (w *world) add(key string, args ...string) map[string]any {
	w.T.Helper()
	return w.call(0, append([]string{"add", key, "--project", "shop", "--prompt", "-"}, args...)...)
}

func (w *world) count(want int) {
	w.T.Helper()
	var n int
	if err := w.db.QueryRow("SELECT count(*) FROM orchestration_v2_projection_threads").Scan(&n); err != nil || n != want {
		w.T.Fatal(n, err)
	}
}

func TestOneStart(t *testing.T) {
	w := setup(t, 2)
	var wg sync.WaitGroup
	for _, pair := range [][2]string{{"abc", "abc"}, {"next", "last"}} {
		var created, limited atomic.Int32
		for i, name := range []string{"one", "two"} {
			wg.Go(func() {
				var a answer
				err := w.Node[name].JSON(t.Context(), "one", "POST", "/work/add", request{Key: pair[i], Project: "shop", Prompt: prompt}, &a)
				var failed *node.Failed
				if errors.As(err, &failed) && failed.Status == 429 {
					limited.Add(1)
					return
				}
				if err != nil || a.Work.Machine != "two" {
					t.Error(a, err)
				}
				if a.Created {
					created.Add(1)
				}
			})
		}
		wg.Wait()
		if created.Load() != 1 || (pair[0] != pair[1]) != (limited.Load() == 1) {
			t.Fatal(created.Load(), limited.Load())
		}
	}
	w.count(2)
	runGit(t, w.repo, "commit", "-qm", "later", "--allow-empty")
	if w.add("abc")["created"] != false {
		t.Fatal("HEAD moved")
	}
	w.call(1, "add", "abc", "--project", "shop", "--base", runGit(t, w.repo, "rev-parse", "HEAD"), "--prompt", "-")
	w.call(1, "add", "abc", "--project", "elsewhere", "--prompt", "-")
	w.call(0, "rm", "abc")
	w.call(3, "add", "more", "--project", "shop", "--prompt", "-")
	if len(w.call(0, "list")["work"].([]any)) != 1 {
		t.Fatal("recorded beyond the limit")
	}
	w.count(2)
}

func TestReceipts(t *testing.T) {
	w := setup(t, 20)
	w.lost.Store(true)
	a := w.add("first")
	if a["thread"] == "" || a["status"] != "running" {
		t.Fatal(a)
	}
	b := w.add("second", "--title", "unanswered")
	if problem, _ := b["work"].(map[string]any)["problem"].(string); b["thread"] != "" || b["status"] != "unconfirmed" || !strings.Contains(problem, "reply lost") {
		t.Fatal(b)
	}
	if w.add("second")["created"] != false {
		t.Fatal("reissued an ambiguous start")
	}
	w.count(2)
	if retry := w.call(0, "retry", "second"); retry["thread"] == "" || retry["attempt"] != float64(2) {
		t.Fatal(retry)
	}
	w.count(3)
	// An older hub backup knows nothing of the first start.
	end, err := w.h.BeginWrite()
	must(t, err)
	_, err = w.h.db.DB().Exec("DELETE FROM work WHERE key='first'")
	end()
	must(t, err)
	if got := w.add("first"); got["created"] != false || got["thread"] != a["thread"] {
		t.Fatal(got)
	}
	w.count(3)
	st, err := os.Stat(workDir(w.Node["two"], "first", "prompt"))
	must(t, err)
	if st.Mode().Perm() != 0600 {
		t.Fatal(st.Mode())
	}
	if _, err = os.Stat(workDir(w.Node["one"], "first", "prompt")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	// A paused or disabled hub may not start a second agent.
	ctx := t.Context()
	must(t, w.h.PauseWrites(ctx))
	w.call(1, "retry", "first")
	w.call(1, "rm", "first")
	must(t, w.h.ResumeWrites())
	_, err = w.h.Save(ctx, "one", "disable work", func(f settings.Files) (map[string]string, error) {
		cfg := f.Network()
		cfg.Agents.Off = true
		return map[string]string{"network.yaml": settings.Encode(cfg)}, nil
	})
	must(t, err)
	w.call(1, "add", "off", "--project", "shop", "--prompt", "-")
	w.call(1, "retry", "first")
	w.count(3)
	w.Stop("one")
	if !strings.Contains(w.call(1, "add", "away", "--project", "shop", "--prompt", "-")["error"].(string), "hub") {
		t.Fatal("hub away")
	}
}

// A start that never reached the machine must not lock its key.
func TestStartCutOff(t *testing.T) {
	w := setup(t, 20)
	exec := func(sql string, args ...any) {
		t.Helper()
		end, err := w.h.BeginWrite()
		must(t, err)
		defer end()
		_, err = w.h.db.DB().Exec(sql, args...)
		must(t, err)
	}
	w.cut.Store(true)
	if a := w.add("never"); a["status"] != "unconfirmed" {
		t.Fatal(a)
	}
	w.cut.Store(false)
	if text := w.call(1, "retry", "never")["error"].(string); !strings.Contains(text, "work rm never") {
		t.Fatal(text)
	}
	w.call(0, "rm", "never")
	first := w.add("never")
	if first["status"] != "running" {
		t.Fatal(first)
	}
	w.count(1)
	for _, next := range []string{"retry", "rm"} {
		w.cut.Store(true)
		if a := w.call(0, "retry", "never"); a["status"] != "unconfirmed" {
			t.Fatal(a)
		}
		w.cut.Store(false)
		w.call(0, next, "never")
	}
	w.count(2)

	// The hub comes back from a backup from before the retry.
	w.add("behind")
	w.call(0, "retry", "behind")
	w.count(4)
	exec("DELETE FROM work WHERE key='behind' AND attempt=2")
	exec("UPDATE work SET latest=1 WHERE key='behind'")
	w.call(1, "retry", "behind")
	w.count(4)
	if got := w.call(0, "show", "behind"); len(got["attempts"].([]any)) != 2 || got["attempt"] != float64(2) {
		t.Fatal("the hub did not take over what the machine knows", got)
	}
	w.call(0, "retry", "behind")
	w.count(5)
	w.call(0, "rm", "behind")
}

// A repository can name programs for its files. LYNK looks at it without starting them.
func checkGitStartsNothing(t *testing.T, n *node.Node) {
	t.Helper()
	repo := workDir(n, "fix", "source")
	must(t, os.MkdirAll(repo, 0700))
	runGit(t, repo, "init", "-q", "-b", "main")
	must(t, node.WriteFile(filepath.Join(repo, "a"), []byte("one")))
	runGit(t, repo, "add", "a")
	runGit(t, repo, "commit", "-qm", "base")
	base, dir := runGit(t, repo, "rev-parse", "HEAD"), filepath.Join(t.TempDir(), "tree")
	runGit(t, repo, "worktree", "add", "-q", dir, "-b", "work")
	must(t, node.WriteFile(filepath.Join(dir, "a"), []byte("two")))
	runGit(t, dir, "commit", "-qam", "fix")
	mark := filepath.Join(t.TempDir(), "ran")
	must(t, node.WriteFile(filepath.Join(repo, ".git/info/attributes"), []byte("* filter=own")))
	for _, kind := range []string{"clean", "smudge", "process"} {
		runGit(t, repo, "config", "filter.own."+kind, "touch "+mark+"; cat")
	}
	runGit(t, repo, "config", "filter.own.required", "true")
	runGit(t, repo, "config", "core.fsmonitor", "touch "+mark)
	must(t, os.Chtimes(filepath.Join(dir, "a"), time.Now(), time.Now().Add(-time.Hour)))
	got := resultCommit(t.Context(), n, attempt{Work: Work{Base: base, Dir: dir}, Root: "fix"})
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("ran a program of the repository")
	}
	if got == "" || got == base {
		t.Fatal("no result", got)
	}
}

func shop(t *testing.T) (*node.Node, string) {
	n := testnet.New(t, "one").Node["one"]
	f := n.Settings()
	f.Data["projects/shop.yaml"] = "repo: sample/shop\n"
	must(t, node.WriteJSON(n.Data("settings.json"), f))
	repo := filepath.Join(n.Home, "code/shop")
	must(t, os.MkdirAll(repo, 0700))
	runGit(t, repo, "init", "-q", "-b", "main")
	return n, repo
}

// A review gets what came after the base, also when newer changes of others were merged, and nothing from before it.
func TestReviewHistory(t *testing.T) {
	t.Parallel()
	n, repo := shop(t)
	checkGitStartsNothing(t, n)
	commit := func(dir, file, text string) string {
		t.Helper()
		must(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, file)), 0700))
		must(t, node.WriteFile(filepath.Join(dir, file), []byte(text)))
		runGit(t, dir, "add", "-f", file)
		runGit(t, dir, "commit", "-qm", file)
		return runGit(t, dir, "rev-parse", "HEAD")
	}
	commit(repo, ".env", "old key")
	runGit(t, repo, "rm", "-q", ".env")
	base := commit(repo, "base", "1")
	runGit(t, repo, "checkout", "-qb", "fix")
	commit(repo, "fix-1", "1")
	runGit(t, repo, "checkout", "-q", "main")
	for _, name := range []string{"other-1", "other-2", "other-3"} {
		commit(repo, name, "1")
	}
	runGit(t, repo, "checkout", "-q", "fix")
	runGit(t, repo, "merge", "-qm", "merge", "main")
	head := commit(repo, "fix-2", "1")
	work := func(key, source, since, base string) attempt {
		must(t, os.MkdirAll(workDir(n, key, ""), 0700))
		return attempt{Work: Work{Key: key, Project: "shop", Base: base, Isolated: true}, Root: key, SourceRoot: source, Since: since}
	}
	review, err := repository(t.Context(), n, work("review", "", base, head))
	must(t, err)
	if got := runGit(t, review, "log", "--format=%s", "base"); strings.Count(got, "\n") != 6 || strings.Contains(got, ".env") {
		t.Fatal(got)
	}
	if got := runGit(t, review, "diff", "--name-only", "before", "base"); got != "fix-1\nfix-2\nother-1\nother-2\nother-3" {
		t.Fatal(got)
	}
	// A review of that review, from a repository that is not complete itself.
	runGit(t, review, "checkout", "-q", "work")
	last := commit(review, "note", "1")
	next, err := repository(t.Context(), n, work("next", "review", head, last))
	must(t, err)
	if got := runGit(t, next, "log", "--format=%s", "base"); got != "note\nfix-2" {
		t.Fatal(got)
	}
	// Git names equal files only once.
	commit(repo, "app/.env.example", "same")
	if _, err = repository(t.Context(), n, work("keys", "", "", commit(repo, "web/.env", "same"))); err == nil || !strings.Contains(err.Error(), "web/.env") {
		t.Fatal(err)
	}
}

func (w *world) state(thread any, status string) {
	w.T.Helper()
	_, err := w.db.Exec("UPDATE orchestration_v2_projection_runs SET status=? WHERE thread_id=?", status, thread)
	must(w.T, err)
}

func TestIsolatedAndDelivery(t *testing.T) {
	w := setup(t, 20)
	ctx := t.Context()
	must(t, node.WriteFile(filepath.Join(w.repo, "file"), []byte("text")))
	runGit(t, w.repo, "add", "file")
	runGit(t, w.repo, "commit", "-qm", "second")
	a := w.add("fix/a", "--isolated", "--then", "done")
	if a["thread"] == "" {
		t.Fatal(a)
	}
	dir := a["folder"].(string)
	repo := workDir(w.Node["two"], "fix/a", "source")
	if runGit(t, dir, "remote") != "" || runGit(t, dir, "rev-list", "--count", "HEAD") != "1" {
		t.Fatal("not isolated")
	}
	if _, err := os.Stat(filepath.Join(dir, ".env")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	w.call(1, "rm", "fix/a")
	w.state(a["thread"], "waiting")
	must(t, w.h.check(ctx))
	if len(w.messages) != 0 || w.call(0, "show", "fix/a")["status"] != "waiting" {
		t.Fatal("waiting counts as done")
	}
	runGit(t, dir, "commit", "-qm", "fixed", "--allow-empty")
	sha := runGit(t, dir, "rev-parse", "HEAD")
	w.state(a["thread"], "completed")
	dirty := filepath.Join(dir, "extra")
	must(t, node.WriteFile(dirty, nil))
	if w.call(0, "show", "fix/a")["commit"] != "" {
		t.Fatal("dirty result")
	}
	w.call(1, "add", "review", "--project", "shop", "--from", "fix/a", "--prompt", "-")
	must(t, os.Remove(dirty))
	w.later.Store(true)
	if !errors.Is(w.h.check(ctx), hook.ErrLater) {
		t.Fatal("expected another delivery attempt")
	}
	w.later.Store(false)
	must(t, w.h.check(ctx))
	must(t, w.h.check(ctx))
	if len(w.messages) != 1 {
		t.Fatal(len(w.messages))
	}
	msg := <-w.messages
	var body map[string]string
	must(t, json.Unmarshal(msg.Body, &body))
	if !strings.HasPrefix(msg.ID, "work/fix/a/1/") || msg.Via != "work" || body["commit"] != sha || body["link"] != a["link"] || len(body) != 7 {
		t.Fatal(msg.ID, body)
	}
	b := w.add("review", "--from", "fix/a", "--isolated")
	if b["base"] != sha || b["thread"] == "" || b["machine"] != "two" {
		t.Fatal(b)
	}
	review := b["folder"].(string)
	if runGit(t, review, "rev-parse", "before") != a["base"] || runGit(t, review, "log", "--format=%s", "before..HEAD") != "fixed" || runGit(t, review, "rev-list", "--count", "HEAD") != "2" {
		t.Fatal("a review does not see what changed, or more than that")
	}
	w.call(1, "rm", "fix/a")
	w.state(b["thread"], "completed")
	// What the first agent left in the Git configuration must not run when the next attempt is checked out.
	ran := filepath.Join(w.Node["two"].Home, "ran")
	runGit(t, repo, "config", "filter.x.smudge", "touch "+ran)
	must(t, node.WriteFile(filepath.Join(repo, ".git/info/attributes"), []byte("* filter=x\n")))
	w.call(0, "rm", "review")
	retry := w.call(0, "retry", "fix/a")
	if _, err := os.Stat(ran); !os.IsNotExist(err) || retry["folder"] == dir {
		t.Fatal("not a clean start", err)
	}
	w.state(retry["thread"], "interrupted")
	must(t, w.h.check(ctx))
	must(t, w.h.check(ctx))
	if len(w.messages) != 1 || !strings.HasPrefix((<-w.messages).ID, "work/fix/a/2/") {
		t.Fatal("missing or duplicate second delivery")
	}
	if len(w.call(0, "show", "fix/a")["attempts"].([]any)) != 2 {
		t.Fatal("lost history")
	}
	old, err := w.h.db.Work(ctx, "fix/a")
	must(t, err)
	old.Ended = time.Now().Add(-91 * 24 * time.Hour)
	end, err := w.h.BeginWrite()
	must(t, err)
	must(t, w.h.db.UpdateWork(ctx, old))
	end()
	must(t, w.h.check(ctx))
	if _, err = os.Stat(repo); !os.IsNotExist(err) {
		t.Fatal("isolated repository left behind", err)
	}
	// All of it ran in the one project of LYNK, and its threads went with it.
	if ps, err := t3.Projects(ctx, w.Node["two"]); err != nil || len(ps) != 1 || ps[0].Title != "Automations" {
		t.Fatal(ps, err)
	}
	var left int
	if must(t, w.db.QueryRow("SELECT count(*) FROM orchestration_v2_projection_threads WHERE deleted_at IS NULL").Scan(&left)); left != 0 {
		t.Fatal("threads left behind", left)
	}
	// An answer that got lost: the folder leads to the thread, and the folder stays while an agent works there.
	silent := w.add("silent", "--isolated", "--title", "silent")
	if silent["status"] != "unconfirmed" || silent["thread"] != "" {
		t.Fatal(silent)
	}
	w.call(1, "rm", "silent")
	found := w.call(0, "show", "silent")["work"].(map[string]any)
	if found["status"] != "running" || found["thread"] == "" || found["problem"] != nil {
		t.Fatal(found)
	}
	w.state(found["thread"], "completed")
	w.call(0, "rm", "silent")
	if _, err := os.Stat(found["dir"].(string)); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	// The folder of a start that may still come stays too, until it is old.
	late := w.add("late", "--isolated", "--title", "late") // call checks that no answer repeats the prompt
	if late["status"] != "unconfirmed" {
		t.Fatal(late)
	}
	w.call(1, "rm", "late")
	past := time.Now().Add(-time.Hour)
	must(t, os.Chtimes(workDir(w.Node["two"], "late", "receipt.json"), past, past))
	w.call(0, "rm", "late")
	// Older work has a project of its own, and a retry after the update runs in LYNK's. Both hold the folder.
	mixed := w.add("mixed", "--isolated")
	w.state(mixed["thread"], "completed")
	source := workDir(w.Node["two"], "mixed", "source")
	_, err = w.db.Exec(`INSERT INTO projection_projects VALUES('old','shop · mixed',?,'[]',0,NULL,NULL,NULL);
INSERT INTO orchestration_v2_projection_threads VALUES('old','old','{}',NULL);
INSERT INTO orchestration_v2_projection_runs VALUES('old','running',1)`, source)
	must(t, err)
	w.call(1, "rm", "mixed")
	if _, err := os.Stat(source); err != nil {
		t.Fatal(err)
	}
	w.state("old", "completed")
	w.call(0, "rm", "mixed")
	// The same key again must not look like a repeated delivery to the hook.
	again := w.add("fix/a", "--then", "done")
	w.state(again["thread"], "completed")
	must(t, w.h.check(ctx))
	if id := (<-w.messages).ID; id == msg.ID {
		t.Fatal("two works, one delivery id")
	}
	// Keys can be in any folder.
	must(t, os.MkdirAll(filepath.Join(w.repo, "apps/web"), 0700))
	must(t, node.WriteFile(filepath.Join(w.repo, "apps/web/.env"), []byte("test")))
	runGit(t, w.repo, "add", "-f", "apps/web/.env")
	runGit(t, w.repo, "commit", "-qm", "keys")
	if got := w.add("nested", "--isolated"); got["status"] != "failed" || !strings.Contains(got["work"].(map[string]any)["problem"].(string), "apps/web/.env") {
		t.Fatal(got)
	}
}
