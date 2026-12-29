package artifact

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/testnet"
)

func TestBackupMoveAndRecovery(t *testing.T) {
	w := testnet.New(t, "hub", "backup", "new", "replacement")
	ctx := t.Context()
	hub := w.Node["hub"]
	if e := os.MkdirAll(hub.Data("vault"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := git(ctx, hub.Data("vault"), "init", "-b", "main"); e != nil {
		t.Fatal(e)
	}
	if e := git(ctx, hub.Data("vault"), "-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "initial"); e != nil {
		t.Fatal(e)
	}
	hook := func(d *node.Daemon) { start(d, 0) }
	w.Start("hub", hook)
	w.Start("backup", hook)
	w.Start("new", hook)
	t.Setenv("LYNK_HOME", hub.Home)
	var log strings.Builder
	run := func(in string, args ...string) int {
		log.Reset()
		return cli.Commands(Commands()).Main(ctx, args, strings.NewReader(in), &log, &log)
	}
	if run("hello", "artifact", "publish", "-", "--as", "hello.md") != 0 {
		t.Fatal(log.String())
	}
	b := w.Node["backup"]
	state := backupStatus{}
	if err := takeBackup(ctx, b, &state, false); err != nil {
		t.Fatal(err)
	}
	if state.Drill.IsZero() {
		t.Fatal("restore drill missing")
	}
	var corrupted string
	first := b.Data("backups", state.Last, "artifacts", "objects")
	if e := filepath.WalkDir(first, func(path string, d os.DirEntry, e error) error {
		if e == nil && !d.IsDir() {
			corrupted = path
		}
		return e
	}); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(corrupted, []byte("damaged"), 0600); e != nil {
		t.Fatal(e)
	}
	if err := takeBackup(ctx, b, &state, false); err != nil {
		t.Fatal(err)
	}
	if err := store.InspectCopy(ctx, b.Data("backups", state.Last, "artifacts"), nil); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LYNK_HOME", w.Node["replacement"].Home)
	if run("", "admin", "recover", "--from", "backup") == 0 {
		t.Fatal("live hub allowed recovery")
	}
	w.Stop("hub")
	t.Setenv("LYNK_HOME", w.Node["replacement"].Home)
	if run("", "admin", "recover") != 0 || !strings.Contains(log.String(), state.Last+" on backup") {
		t.Fatal(log.String())
	}
	restored, e := node.OpenAt(w.Node["replacement"].Home)
	if e != nil || !restored.IsHub() {
		t.Fatal(e)
	}
	if e := store.InspectCopy(ctx, restored.Data("artifacts"), nil); e != nil {
		t.Fatal(e)
	}
	if e := git(ctx, restored.Data("vault"), "fsck", "--strict"); e != nil {
		t.Fatal(e)
	}
	if restored.Settings().Network().Term != 1 {
		t.Fatal("term")
	}
	w.Start("replacement", hook)
	old := w.Start("hub", hook)
	w.Wait("old hub steps down", func() bool { _, e := os.Stat(old.Data("switch.json")); return e == nil })
	if _, err := old.BeginWrite(); !errors.Is(err, node.ErrPaused) {
		t.Fatal("old hub still writable")
	}
	w.Stop("hub")
	old = w.Start("hub", hook)
	if old.IsHub() || old.Settings().Network().Hub != "replacement" {
		t.Fatal("old hub did not follow")
	}
	if _, err := os.Stat(old.Data("artifacts")); !os.IsNotExist(err) {
		t.Fatal("did not archive old hub data")
	}
	if _, err := os.Stat(old.Data("writes-paused")); !os.IsNotExist(err) {
		t.Fatal("stale pause")
	}
	w.Wait("third member follows", func() bool { return b.Settings().Network().Hub == "replacement" })

}
func TestRetention(t *testing.T) {
	now := time.Date(2026, 11, 10, 16, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	for i, h := range []int{900, 70, 69, 68, 67, 12, 11, 10} {
		at := now.Add(-time.Duration(h) * time.Hour).Format(stamp)
		snap := snapshot{At: at}
		if i >= 3 {
			snap.Purged = 1
		}
		if err := node.WriteJSON(filepath.Join(dir, at, "copy.json"), snap); err != nil {
			t.Fatal(err)
		}
	}
	if err := thin(dir, now); err != nil {
		t.Fatal(err)
	}
	list, _ := os.ReadDir(dir)
	if len(list) != 5 {
		t.Fatal(len(list))
	}
}
func TestSuspiciousDeletions(t *testing.T) {
	ctx := context.Background()
	n := testnet.New(t, "one", "two").Node["one"]
	s, e := store.Open(n.Data("artifacts"))
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	s.MinFree = 0
	who, e := s.Writer(ctx, "one", true)
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(t.TempDir(), "source")
	os.WriteFile(path, []byte("sample"), 0600)
	sum, _ := digest(path, false)
	if e := s.Put(ctx, who.Space, sum, strings.NewReader("sample")); e != nil {
		t.Fatal(e)
	}
	var ids []string
	for range 2 {
		item, _, e := s.Publish(ctx, who, "", store.Draft{Title: "page", Files: []store.File{{Path: "a", Digest: sum}}})
		if e != nil {
			t.Fatal(e)
		}
		ids = append(ids, item.ID)
	}
	copyDB := func() string {
		dir := t.TempDir()
		os.Mkdir(filepath.Join(dir, "artifacts"), 0700)
		p, e := s.Snapshot(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if e := os.Rename(p, copyFile(dir, "artifacts")); e != nil {
			t.Fatal(e)
		}
		node.WriteJSON(filepath.Join(dir, "copy.json"), snapshot{})
		return dir
	}
	old := copyDB()
	for _, id := range ids {
		if _, e := s.Purge(ctx, who, id, 0); e != nil {
			t.Fatal(e)
		}
	}
	now := copyDB()
	if e := compare(ctx, now, old, &snapshot{}, false); e == nil {
		t.Fatal("mass deletion ignored")
	}
	if e := compare(ctx, old, now, &snapshot{}, false); e == nil {
		t.Fatal("rewritten history ignored")
	}
	if e := compare(ctx, now, old, &snapshot{}, true); e != nil {
		t.Fatal(e)
	}
}

// Recreate each durable boundary. The command owns no state, so disconnecting
// it means no subsequent RPC from the command. Restart the indicated daemon
// with only its own disk. Background repair must make the decision stick.
func TestInterruptedMoves(t *testing.T) {
	for _, step := range []string{"intent", "paused", "copied", "commit", "promoted"} {
		for _, lost := range []string{"command", "old", "new"} {
			t.Run(step+"/"+lost, func(t *testing.T) {
				w := testnet.New(t, "old", "new")
				ctx := t.Context()
				must := func(e error) {
					t.Helper()
					if e != nil {
						t.Fatal(e)
					}
				}
				exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
				hook := func(d *node.Daemon) { start(d, 0) }
				// Set the initial state without the move worker running.
				var s *store.Store
				old := w.Start("old", func(d *node.Daemon) {
					var e error
					s, e = store.Open(d.Data("artifacts"))
					must(e)
					s.MinFree = 0
					serveCopies(d, s)
					d.Go(func(ctx context.Context) { <-ctx.Done(); s.Close() })
				})
				next := w.Start("new", hook)
				maker, e := s.Writer(ctx, "old", true)
				must(e)
				sum := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("before")))
				must(s.Put(ctx, maker.Space, sum, strings.NewReader("before")))
				item, _, e := s.Publish(ctx, maker, "", store.Draft{Title: "before", Files: []store.File{{Path: "a.md", Digest: sum}}})
				must(e)
				m := transfer{ID: store.NewID(), Target: "new", Step: "copy", Rev: old.Settings().Rev}
				path := old.Data("hub-move.json")
				must(node.WriteJSON(path, m))
				if step != "intent" {
					must(old.PauseWrites(ctx, m.ID))
					if old.ResumeWrites("another") == nil {
						t.Fatal("released another move")
					}
				}
				if step != "intent" && step != "paused" {
					must(old.JSON(ctx, "new", "POST", "/handover", m, nil))
				}
				if step == "commit" || step == "promoted" {
					m.Step = "commit"
					must(node.WriteJSON(path, m))
				}
				if step == "promoted" {
					must(finishMove(ctx, old, m))
				}
				if lost == "new" {
					w.Stop("new")
					next = w.Start("new", hook)
				}
				if lost == "old" {
					w.Stop("old")
					old = w.Start("old", hook)
				} else {
					if step != "promoted" {
						must(finishMove(ctx, old, m))
					}
				}
				winner := old
				if m.Step == "commit" {
					if !next.IsHub() {
						w.Wait("target journals promotion", func() bool { return exists(next.Data("switch.json")) })
						w.Stop("new")
						next = w.Start("new", hook)
					}
					w.Wait("old hub retires", func() bool { return exists(old.Data("switch.json")) })
					w.Stop("old")
					old = w.Start("old", hook)
					winner = next
				} else {
					w.Wait("old hub resumes", func() bool { return !exists(path) })
				}
				if next.IsHub() == old.IsHub() || !winner.IsHub() {
					t.Fatal("wrong winner")
				}
				end, err := winner.BeginWrite()
				must(err)
				end()
				w.Stop(winner.Name)
				check, e := store.Open(winner.Data("artifacts"))
				must(e)
				defer check.Close()
				got, e := check.Item(ctx, maker.Space, item.ID, 1)
				must(e)
				if got.Title != "before" {
					t.Fatal("lost earlier write")
				}
				must(store.InspectCopy(ctx, winner.Data("artifacts"), nil))
			})
		}
	}
}

func TestMoveBackAndRetry(t *testing.T) {
	w := testnet.New(t, "first", "second")
	hook := func(d *node.Daemon) { start(d, 0) }
	old := w.Start("first", hook)
	if e := Handover(t.Context(), old.Node, "second"); e == nil {
		t.Fatal("moved to an absent peer")
	}
	if end, e := old.BeginWrite(); e != nil {
		t.Fatal(e)
	} else {
		end()
	}
	next := w.Start("second", hook)
	for i := range 2 {
		for _, file := range []string{"backup-watch", "backup-overdue"} {
			path := next.Data(file)
			if e := node.WriteFile(path, nil); e != nil {
				t.Fatal(e)
			}
			past := time.Now().Add(-31 * 24 * time.Hour)
			if e := os.Chtimes(path, past, past); e != nil {
				t.Fatal(e)
			}
		}
		if e := Handover(t.Context(), old.Node, next.Name); e != nil {
			t.Fatal(e)
		}
		if e := Handover(t.Context(), old.Node, next.Name); e == nil {
			t.Fatal("accepted another move")
		}
		if _, e := old.BeginWrite(); e == nil {
			t.Fatal("another move resumed writes")
		}
		w.Stop(next.Name)
		next = w.Start(next.Name, hook)
		if info, e := os.Stat(next.Data("backup-watch")); e == nil && time.Since(info.ModTime()) > 24*time.Hour {
			t.Fatal("stale backup watch")
		}
		if _, e := os.Stat(next.Data("backup-overdue")); !os.IsNotExist(e) {
			t.Fatal("stale alarm")
		}
		if !next.IsHub() || next.Settings().Network().Term != uint64(i+1) {
			t.Fatal("not promoted")
		}
		if next.Settings().Network().Backup != old.Name {
			t.Fatal("the new hub has no place for its copies")
		}
		w.Wait("demotion", func() bool { _, e := os.Stat(old.Data("switch.json")); return e == nil })
		if have := latest(old.Node); have == "" || store.InspectCopy(t.Context(), old.Data("backups", have, "artifacts"), nil) != nil {
			t.Fatal("no good copy of the old hub", have)
		}
		w.Stop(old.Name)
		old = w.Start(old.Name, hook)
		if old.IsHub() {
			t.Fatal("old hub still active")
		}
		old, next = next, old
	}
}

// The new hub is lost before it had a backup. The old one kept a checked copy when it stepped down.
func TestLoseNewHubAtOnce(t *testing.T) {
	w := testnet.New(t, "first", "second", "third")
	hook := func(d *node.Daemon) { start(d, 0) }
	old := w.Start("first", hook)
	w.Start("second", hook)
	w.Start("third", hook)
	var log strings.Builder
	run := func(in string, args ...string) int {
		log.Reset()
		return cli.Commands(Commands()).Main(t.Context(), args, strings.NewReader(in), &log, &log)
	}
	t.Setenv("LYNK_HOME", old.Home)
	if run("hello", "artifact", "publish", "-", "--as", "hello.md") != 0 {
		t.Fatal(log.String())
	}
	if e := Handover(t.Context(), old.Node, "second"); e != nil {
		t.Fatal(e)
	}
	w.Stop("second")
	w.Start("second", hook) // as the service does after a change of role
	w.Wait("the old hub to step down", func() bool { _, e := os.Stat(old.Data("switch.json")); return e == nil })
	w.Stop("second")
	w.Stop("first")
	if e := os.RemoveAll(w.Node["second"].Home); e != nil {
		t.Fatal(e)
	}
	w.Start("first", hook)
	third := w.Node["third"]
	t.Setenv("LYNK_HOME", third.Home)
	if run("", "admin", "recover") != 0 || !strings.Contains(log.String(), " on first") {
		t.Fatal(log.String())
	}
	w.Wait("the change of role", func() bool { _, e := os.Stat(third.Data("switch.json")); return e == nil })
	w.Stop("third")
	now := w.Start("third", hook)
	if !now.IsHub() {
		t.Fatal("not the hub")
	}
	if run("", "artifact", "list") != 0 || !strings.Contains(log.String(), "hello") {
		t.Fatal(log.String())
	}
}

func TestBackupRejectsReplacedVault(t *testing.T) {
	w := testnet.New(t, "one", "two")
	ctx := t.Context()
	hub := w.Node["one"]
	vault := hub.Data("vault")
	initVault := func(reason string) {
		t.Helper()
		if e := os.MkdirAll(vault, 0700); e != nil {
			t.Fatal(e)
		}
		if e := git(ctx, vault, "init", "-b", "main"); e != nil {
			t.Fatal(e)
		}
		if e := git(ctx, vault, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", reason); e != nil {
			t.Fatal(e)
		}
	}
	initVault("original")
	w.Start("one", func(d *node.Daemon) { start(d, 0) })
	var status backupStatus
	b := w.Node["two"]
	if err := takeBackup(ctx, b, &status, false); err != nil {
		t.Fatal(err)
	}
	good := status.Last
	if e := os.Rename(vault, hub.Data("previous")); e != nil {
		t.Fatal(e)
	}
	initVault("empty replacement")
	if e := takeBackup(ctx, b, &status, false); e == nil || !strings.Contains(e.Error(), "vault history") {
		t.Fatal("accepted replacement", e)
	}
	if latest(b) != good {
		t.Fatal("replaced last good copy")
	}
}

func TestCleanInterruptedBackup(t *testing.T) {
	n := &node.Node{Home: t.TempDir()}
	old := time.Now().UTC().Add(-31 * 24 * time.Hour).Format(stamp)
	recent := time.Now().UTC().Format(stamp)
	obsolete := []string{"old-hub-" + old, "backups/.part-1", "backups/.drill-2", "backups/.deleting-" + old, "move-1", "final-2", "recover-3", "bundle-4"}
	keep := []string{"old-hub-" + recent, "incoming-hub", "backups/" + recent, "backups/held", "vault"}
	for _, p := range append(obsolete, keep...) {
		if e := os.MkdirAll(n.Data(p), 0700); e != nil {
			t.Fatal(e)
		}
	}
	if e := cleanUp(n, true); e != nil {
		t.Fatal(e)
	}
	for _, p := range obsolete {
		if _, e := os.Stat(n.Data(p)); !os.IsNotExist(e) {
			t.Fatal("stale", p)
		}
	}
	for _, p := range keep {
		if _, e := os.Stat(n.Data(p)); e != nil {
			t.Fatal("lost", p)
		}
	}
}

func TestRecoverLostMoveTarget(t *testing.T) {
	w := testnet.New(t, "old", "new")
	hook := func(d *node.Daemon) { start(d, 0) }
	old := w.Start("old", hook)
	target := w.Start("new", hook)
	t.Setenv("LYNK_HOME", old.Home)
	if err := Handover(t.Context(), old.Node, "new"); err != nil {
		t.Fatal(err)
	}
	w.Stop("new") // The target has the promotion journal, but never answered as hub.
	path := old.Data("hub-move.json")
	past := time.Now().Add(-10 * time.Minute)
	if e := os.Chtimes(path, past, past); e != nil {
		t.Fatal(e)
	}
	w.Stop("old")
	old = w.Start("old", hook)
	if !strings.Contains(old.MoveProblem(), "lynk admin recover --force") {
		t.Fatal("missing recovery hint")
	}
	run := func(ok bool, args ...string) string {
		t.Helper()
		var log strings.Builder
		code := cli.Commands(Commands()).Main(t.Context(), args, strings.NewReader(""), &log, &log)
		if (code == 0) != ok {
			t.Fatal(code, log.String())
		}
		return log.String()
	}
	run(false, "admin", "recover")
	if _, e := old.BeginWrite(); !errors.Is(e, node.ErrPaused) {
		t.Fatal("released without force")
	}
	if !strings.Contains(run(true, "admin", "recover", "--force"), "may be lost") {
		t.Fatal("no loss warning")
	}
	run(false, "admin", "recover", "--force")
	w.Stop("old")
	old = w.Start("old", hook)
	if old.Settings().Network().Term != 2 || old.MoveProblem() != "" {
		t.Fatal("wrong term or stale warning")
	}
	if end, e := old.BeginWrite(); e != nil {
		t.Fatal(e)
	} else {
		end()
	}
	target = w.Start("new", hook)
	w.Wait("the late target retires", func() bool { _, err := os.Stat(target.Data("switch.json")); return err == nil })
	if _, err := target.BeginWrite(); !errors.Is(err, node.ErrPaused) {
		t.Fatal("late writer")
	}
	w.Stop("new")
	target = w.Start("new", hook)
	if target.IsHub() || target.Settings().Network().Term != 2 {
		t.Fatal("late target won")
	}
}

func TestDiscardCancelledTransfer(t *testing.T) {
	w := testnet.New(t, "hub", "member")
	hook := func(d *node.Daemon) { start(d, 0) }
	d := w.Start("hub", hook)
	n := w.Node["member"]
	path := d.Data("hub-move.json")
	dir := n.Data("incoming-hub")
	m := transfer{ID: store.NewID(), Step: "copy", Target: "member"}
	if err := node.WriteJSON(path, m); err != nil {
		t.Fatal(err)
	}
	if err := node.WriteJSON(filepath.Join(dir, "transfer.json"), m); err != nil {
		t.Fatal(err)
	}
	// No hub can confirm cancellation while it is away.
	w.Stop("hub")
	w.Start("member", hook)
	w.Stop("member")
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("dropped an unconfirmed copy")
	}
	w.Start("hub", hook)
	w.Wait("rollback", func() bool { _, err := os.Stat(path); return os.IsNotExist(err) })
	w.Start("member", hook)
	gone := func() bool { _, err := os.Stat(dir); return os.IsNotExist(err) }
	w.Wait("cancelled copy removed", gone)
	// A second abandoned copy is noticed while the member stays up.
	m.ID = store.NewID()
	if e := node.WriteJSON(filepath.Join(dir, "transfer.json"), m); e != nil {
		t.Fatal(e)
	}
	w.Wait("online cleanup", gone)
}

// With one machine there is nowhere to keep a copy, so its age is no alarm, and it does not count once a second one joins.
func TestNoAlarmAlone(t *testing.T) {
	d := testnet.New(t, "alone").Start("alone", func(*node.Daemon) {})
	past := time.Now().Add(-48 * time.Hour)
	if e := errors.Join(node.WriteFile(d.Data("backup-watch"), nil), os.Chtimes(d.Data("backup-watch"), past, past)); e != nil {
		t.Fatal(e)
	}
	if e := backupAlarm(t.Context(), d); e != nil {
		t.Fatal(e)
	}
	for _, file := range []string{"backup-watch", "backup-overdue"} {
		if _, e := os.Stat(d.Data(file)); !os.IsNotExist(e) {
			t.Fatal(file, e)
		}
	}
}
