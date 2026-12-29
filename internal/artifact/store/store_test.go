package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var ctx = context.Background()

// digestOf names some bytes the way objects are named.
func digestOf(b []byte) string { return "sha256:" + hashOf(string(b)) }

func fresh(t *testing.T) (*Store, Who) {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.MinFree = 0
	who, err := s.Writer(ctx, "Ada", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetPublicURL(ctx, who, "http://x"); err != nil {
		t.Fatal(err)
	}
	return s, who
}

func (s *Store) upload(t *testing.T, who Who, text string) File {
	t.Helper()
	d := digestOf([]byte(text))
	if err := s.Put(ctx, who.Space, d, strings.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	return File{Path: "a.md", Digest: d}
}

func (s *Store) publish(t *testing.T, who Who, id, text string, change func(*Draft)) Item {
	t.Helper()
	d := Draft{Title: "x", Files: []File{s.upload(t, who, text)}}
	if change != nil {
		change(&d)
	}
	i, _, err := s.Publish(ctx, who, id, d)
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func healthy(t *testing.T, s *Store) {
	t.Helper()
	if p, err := s.Check(ctx, true); err != nil || len(p) > 0 {
		t.Fatal(p, err)
	}
}

func TestOneProgramPerFolder(t *testing.T) {
	s, _ := fresh(t)
	if _, err := Open(s.dir); err == nil {
		t.Fatal("a second program got in")
	}
}

func TestOddFolderName(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my#data?x=1")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := os.Stat(filepath.Join(dir, "artifacts.db")); err != nil {
		t.Fatal(err)
	}
}

func TestRetryKeys(t *testing.T) {
	s, who := fresh(t)
	key := func(k string) func(*Draft) { return func(d *Draft) { d.Request = k } }
	a := s.publish(t, who, "", "1", key("one"))
	if b := s.publish(t, who, "", "1", key("one")); b.ID != a.ID || b.Latest != 1 {
		t.Fatal("published twice", b)
	}
	other := s.publish(t, who, "", "other", nil)
	if _, _, err := s.Publish(ctx, who, other.ID, Draft{Files: []File{s.upload(t, who, "2")}, Request: "one"}); err == nil {
		t.Fatal("an update was dropped without a word")
	}
	s.publish(t, who, a.ID, "1", key("same")) // nothing changed
	s.publish(t, who, a.ID, "2", nil)
	if i := s.publish(t, who, a.ID, "1", key("same")); i.Latest != 2 {
		t.Fatal("a late retry undid a newer version")
	}
	healthy(t, s)
}

func TestBase(t *testing.T) {
	s, who := fresh(t)
	a := s.publish(t, who, "", "0", nil)
	files := make([]File, 10)
	for i := range files {
		files[i] = s.upload(t, who, strings.Repeat("x", i+1))
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for _, f := range files {
		wg.Go(func() {
			_, _, err := s.Publish(ctx, who, a.ID, Draft{Files: []File{f}, Base: 1})
			var c Conflict
			if err == nil {
				mu.Lock()
				won++
				mu.Unlock()
			} else if !errors.As(err, &c) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if won != 1 {
		t.Fatal(won, "won")
	}
}

func TestPurge(t *testing.T) {
	s, who := fresh(t)
	a := s.publish(t, who, "", "secret", nil)
	ask, err := s.Ask(ctx, who, a.ID, 1, "change the secret")
	if err != nil {
		t.Fatal(err)
	}
	s.publish(t, who, a.ID, "clean", func(d *Draft) { d.Answers, d.Note = ask, "took the secret out"; d.Title = "secret title" })
	s.publish(t, who, a.ID, "clean 2", nil)
	twin := s.publish(t, who, "", "clean", func(d *Draft) { d.Title = "Twin" })
	still, err := s.Purge(ctx, who, a.ID, 2)
	if err != nil || len(still) != 1 || still[0] != "Twin, version 1" {
		t.Fatal(still, err)
	}
	if _, err := s.Purge(ctx, who, a.ID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Object(who.Space, digestOf([]byte("secret"))); err != ErrNotFound {
		t.Fatal("the bytes are still there", err)
	}
	for _, f := range []string{"artifacts.db", "artifacts.db-wal"} {
		b, _ := os.ReadFile(filepath.Join(s.dir, f))
		if bytes.Contains(b, []byte("change the secret")) || bytes.Contains(b, []byte("took the secret out")) {
			t.Fatal(f, "still holds what was purged")
		}
	}
	healthy(t, s)
	if _, err := s.Purge(ctx, who, twin.ID, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Restore(ctx, who, twin.ID); err == nil {
		t.Fatal("restored something that has no content")
	}
	if asks, _ := s.Asks(ctx, who, "open", ""); len(asks) > 0 {
		t.Fatal(asks)
	}
	healthy(t, s)
}

func TestPurgeAndUploadAtOnce(t *testing.T) {
	s, who := fresh(t)
	for range 30 {
		a := s.publish(t, who, "", "same", nil)
		var wg sync.WaitGroup
		wg.Go(func() { s.Purge(ctx, who, a.ID, 0) })
		wg.Go(func() { s.Put(ctx, who.Space, digestOf([]byte("same")), strings.NewReader("same")) })
		wg.Wait()
		healthy(t, s)
	}
}

func TestInterruptedPurgeFinishes(t *testing.T) {
	s, who := fresh(t)
	f := s.upload(t, who, "left over")
	if _, err := s.DB().Exec("DELETE FROM objects; INSERT INTO removals VALUES (?, ?)", who.Space, f.Digest); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err := Open(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := os.Stat(s.objectPath(who.Space, f.Digest)); !os.IsNotExist(err) {
		t.Fatal("still there")
	}
}

func TestCheckFindsDamage(t *testing.T) {
	for name, damage := range map[string]string{
		"log changed":     "UPDATE events SET action = 'x' WHERE seq = 2",
		"log shortened":   "DELETE FROM events WHERE seq = 2",
		"details changed": "UPDATE event_details SET detail = '{}' WHERE seq = 2",
		"details gone":    "DELETE FROM event_details",
		"file swapped":    "UPDATE version_files SET path = 'b.md'",
		"files gone":      "DELETE FROM version_files",
		"object unknown":  "PRAGMA foreign_keys = 0; DELETE FROM objects",
		"version gone":    "UPDATE items SET latest = 5",
	} {
		t.Run(name, func(t *testing.T) {
			s, who := fresh(t)
			s.publish(t, who, "", "1", nil)
			healthy(t, s)
			if _, err := s.DB().Exec(damage); err != nil {
				t.Fatal(err)
			}
			if p, err := s.Check(ctx, true); err != nil || len(p) == 0 {
				t.Fatal("not noticed", err)
			}
		})
	}
	s, who := fresh(t)
	f := s.publish(t, who, "", "12345", nil).Versions[0].Files[0]
	path := s.objectPath(who.Space, f.Digest)
	os.Chmod(path, 0o600)
	os.WriteFile(path, []byte("12x45"), 0o600)
	if p, _ := s.Check(ctx, true); len(p) != 1 || !strings.Contains(p[0], "damaged") {
		t.Fatal(p)
	}
}

func TestSpacesStayApart(t *testing.T) {
	s, who := fresh(t)
	a := s.publish(t, who, "", "1", nil)
	other := who
	other.Space = NewID()
	if _, err := s.DB().Exec("INSERT INTO spaces VALUES (?, 'other', '')", other.Space); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Item(ctx, other.Space, a.ID, 0); err != ErrNotFound {
		t.Fatal(err)
	}
	for _, err := range []error{s.Rename(ctx, other, a.ID, "y"), s.Trash(ctx, other, a.ID)} {
		if err != ErrNotFound {
			t.Fatal(err)
		}
	}
	if _, _, err := s.Publish(ctx, other, "", Draft{Title: "x", Files: []File{{Path: "a", Digest: digestOf([]byte("1"))}}}); err == nil {
		t.Fatal("used bytes of another space")
	}
}

func TestAnOldAskStaysInSight(t *testing.T) {
	s, who := fresh(t)
	i := s.publish(t, who, "", "one", nil)
	id, err := s.Ask(ctx, who, i.ID, 1, "the first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM n WHERE x < 1500)
		INSERT INTO asks (id, space_id, item_id, version, asked_by, asked_at, text, state, place, answer, changed_at)
		SELECT 'later' || x, space_id, item_id, version, asked_by, '2999', text, 'done', '', '', '2000' FROM asks, n`); err != nil {
		t.Fatal(err)
	}
	list := func(state string) string {
		t.Helper()
		asks, err := s.Asks(ctx, who, state, "")
		if err != nil || len(asks) != 1 {
			t.Fatal(state, len(asks), err)
		}
		return asks[0].ID
	}
	if list("waiting") != id || list("open") != id {
		t.Error("it is hidden behind others")
	}
	if _, err := s.Look(ctx, who, i.ID, 1); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond) // times are kept to the millisecond
	if err := s.SetAsk(ctx, who, id, "declined", "", "no"); err != nil {
		t.Fatal(err)
	}
	if list("unseen") != id {
		t.Error("its answer is hidden behind others")
	}
	news, err := s.News(ctx, who)
	if err != nil || len(news) != 1 || news[0].Ask == nil || news[0].Ask.ID != id {
		t.Error(news, err)
	}
}

func TestUnsafeNamesAndCollisions(t *testing.T) {
	for _, names := range [][]string{{"../up"}, {"/abs"}, {"a//b"}, {"a/../b"}, {".git/config"}, {"a/.GIT/hooks/file"}, {"a\\b"}, {"a\nb"}, {"a\x1bb"}, {""}, {"a", "A/b"}, {"café", "cafe\u0301"}} {
		d := Draft{}
		for _, name := range names {
			d.Files = append(d.Files, File{Path: name, Digest: digestOf(nil)})
		}
		if d.check() == nil {
			t.Fatalf("accepted %q", names)
		}
	}
	if (&Draft{Files: make([]File, maxFiles+1)}).check() == nil {
		t.Fatal("too many files accepted")
	}
}
func TestOnlyOneMachineTakesAnAsk(t *testing.T) {
	s, who := fresh(t)
	item := s.publish(t, who, "", "start", nil)
	id, e := s.Ask(ctx, who, item.ID, 1, "edit")
	if e != nil {
		t.Fatal(e)
	}
	var wg sync.WaitGroup
	won := make(chan string, 2)
	for _, name := range []string{"desk", "travel"} {
		agent, e := s.Writer(ctx, name, true)
		if e != nil {
			t.Fatal(e)
		}
		wg.Go(func() {
			if s.SetAsk(ctx, agent, id, "taken", "", "") == nil {
				won <- name
			}
		})
	}
	wg.Wait()
	if len(won) != 1 {
		t.Fatal(len(won))
	}
}
