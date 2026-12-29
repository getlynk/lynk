package store

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestExpiry(t *testing.T) {
	s, who := fresh(t)
	a := s.publish(t, who, "", "one", nil)
	start, _ := time.Parse(timeFormat, a.Created)
	if a.Expires != start.Add(7*24*time.Hour).Format(timeFormat) {
		t.Fatal(a)
	}
	a = s.publish(t, who, a.ID, "shared", func(d *Draft) { d.Expires = "2d" })
	a = s.publish(t, who, a.ID, "three", nil)
	latest, _ := time.Parse(timeFormat, a.Updated)
	end := latest.Add(2 * 24 * time.Hour)
	if a.Expires != end.Format(timeFormat) {
		t.Fatal(a.Expires)
	}
	twin := s.publish(t, who, "", "shared", func(d *Draft) { d.Keep = true })
	if err := s.Trash(ctx, who, twin.ID); err != nil {
		t.Fatal(err)
	}
	trashed, err := s.Item(ctx, who.Space, twin.ID, 0)
	at, _ := time.Parse(timeFormat, trashed.Trashed)
	if err != nil || trashed.DeleteAt != at.Add(30*24*time.Hour).Format(timeFormat) {
		t.Fatal(trashed, err)
	}
	if err := s.Restore(ctx, who, twin.ID); err != nil {
		t.Fatal(err)
	}
	if kept, err := s.Item(ctx, who.Space, twin.ID, 0); err != nil || kept.Expires != "" || kept.DeleteAt != "" {
		t.Fatal(kept, err)
	}
	if err := s.Expire(ctx, end); err != nil {
		t.Fatal(err)
	}
	trash, n, _, err := s.Items(ctx, who.Space, Query{Trashed: true, Limit: 5})
	if err != nil || n != 1 || trash[0].Remaining != 3 || trash[0].DeleteAt != end.Add(30*24*time.Hour).Format(timeFormat) {
		t.Fatal(trash, err)
	}
	minExpiry := time.Now().UTC().Add(7 * 24 * time.Hour).Format(timeFormat)
	if err := s.Restore(ctx, who, a.ID); err != nil {
		t.Fatal(err)
	}
	maxExpiry := time.Now().UTC().Add(7 * 24 * time.Hour).Format(timeFormat)
	if _, err := s.DeleteTrash(ctx, who, a.ID, trash[0].Revision); err == nil {
		t.Fatal("stale confirmation accepted")
	}
	restored, err := s.Item(ctx, who.Space, a.ID, 0)
	if err != nil || restored.DeleteAt != "" || restored.Expires < minExpiry || restored.Expires > maxExpiry {
		t.Fatal(restored, err)
	}
	for _, at := range []time.Time{end.Add(trashLifetime), end.Add(2 * trashLifetime)} {
		if err := s.Expire(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(s.objectPath(who.Space, digestOf([]byte("one")))); !os.IsNotExist(err) {
		t.Fatal("not removed", err)
	}
	if _, err := s.FileOf(ctx, who.Space, twin.ID, 1, "a.md", false); err != nil {
		t.Fatal(err)
	}
	if _, n, _, err := s.Items(ctx, who.Space, Query{Trashed: true, Limit: 5}); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	healthy(t, s)
}

func TestTrashMakesRoom(t *testing.T) {
	s, who := fresh(t)
	live := s.publish(t, who, "", "shared", func(d *Draft) { d.Keep = true })
	shared := s.publish(t, who, "", "shared", func(d *Draft) { d.Expires = "1d" })
	old := s.publish(t, who, "", "older", func(d *Draft) { d.Expires = "2d" })
	recent := s.publish(t, who, "", "newer", nil)
	for _, a := range []Item{shared, old, recent} {
		at, _ := time.Parse(timeFormat, a.Expires)
		if err := s.Expire(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	check := func(a Item, remaining int) {
		t.Helper()
		got, err := s.Item(ctx, who.Space, a.ID, 0)
		if err != nil || got.Remaining != remaining {
			t.Fatal(a.ID, got.Remaining, err)
		}
	}
	s.MaxTotal = live.Size + old.Size + recent.Size
	s.upload(t, who, "older") // the same bytes need no extra room
	large := "will not fit"
	if err := s.Put(ctx, who.Space, digestOf([]byte(large)), strings.NewReader(large)); err != ErrFull {
		t.Fatal(err)
	}
	check(old, 1)
	check(recent, 1)
	s.upload(t, who, "other")
	check(shared, 1) // deleting this would free nothing
	check(old, 0)
	check(recent, 1)

	s.MinFree = ^uint64(0) // simulate low disk space without filling a disk
	if err := s.Expire(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	check(recent, 0)
	if err := s.Put(ctx, who.Space, digestOf([]byte("more")), strings.NewReader("more")); err != ErrFull {
		t.Fatal(err)
	}
	check(shared, 1)
	if _, err := s.FileOf(ctx, who.Space, live.ID, 1, "a.md", false); err != nil {
		t.Fatal(err)
	}
	healthy(t, s)
}

func TestExpiryDate(t *testing.T) {
	at := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	end, interval, err := deadline(at, "2027-01-04", false, 0)
	if err != nil || end != "2027-01-04T00:00:00.000Z" || interval != (60*time.Hour).Milliseconds() {
		t.Fatal(end, interval, err)
	}
	for _, bad := range []string{"2027-01-01", "2027-02-30", "never", "-7d", "0d", "d", "7", "4000d"} {
		if _, _, err := deadline(at, bad, false, 0); err == nil {
			t.Fatal(bad)
		}
	}
	for text, days := range map[string]time.Duration{"1d": 1, "60d": 60} {
		if end, _, err := deadline(at, text, false, 0); err != nil || end != at.Add(days*24*time.Hour).Format(timeFormat) {
			t.Fatal(text, end, err)
		}
	}
}

func TestRestoreKeepsLongLifetime(t *testing.T) {
	s, w := fresh(t)
	a := s.publish(t, w, "", "annual", func(d *Draft) { d.Expires = "365d" })
	if e := s.Trash(ctx, w, a.ID); e != nil {
		t.Fatal(e)
	}
	if e := s.Restore(ctx, w, a.ID); e != nil {
		t.Fatal(e)
	}
	a, e := s.Item(ctx, w.Space, a.ID, 0)
	if e != nil || a.Expires < time.Now().UTC().Add(364*24*time.Hour).Format(timeFormat) {
		t.Fatal(a.Expires, e)
	}
}

func TestRecoveryReservesLostVersionNumbers(t *testing.T) {
	dir := t.TempDir()
	s, e := Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	s.MinFree = 0
	w, e := s.Writer(ctx, "writer", true)
	if e != nil {
		t.Fatal(e)
	}
	a := s.publish(t, w, "", "old", nil)
	if e = s.Close(); e != nil {
		t.Fatal(e)
	}
	if e = Restored(ctx, dir, "new"); e != nil {
		t.Fatal(e)
	}
	s, e = Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	s.MinFree = 0
	next := s.publish(t, w, a.ID, "again", nil)
	if next.Latest <= 2 {
		t.Fatal("reused a lost version")
	}
	if _, e := s.Item(ctx, w.Space, a.ID, 2); e == nil {
		t.Fatal("lost link now works")
	}
	if last := s.publish(t, w, a.ID, "third", nil); last.Latest != next.Latest+1 {
		t.Fatal("skipped more than once")
	}
	healthy(t, s)
}
