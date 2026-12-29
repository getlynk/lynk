package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWorkReservation(t *testing.T) {
	s, _ := fresh(t)
	for _, key := range []string{"", strings.Repeat("k", 129), "a:b", "a\nb"} {
		if _, _, err := s.ReserveWork(ctx, WorkAttempt{Work: Work{Key: key}}, "", 2); err == nil {
			t.Fatal(key)
		}
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			_, _, err := s.ReserveWork(ctx, WorkAttempt{Work: Work{Key: "a/B-2_."}}, "", 2)
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	a, err := s.Work(ctx, "a/B-2_.")
	if err != nil || a.Attempt != 1 {
		t.Fatal(a, err)
	}
	b, created, err := s.ReserveWork(ctx, a, a.ID, 2)
	if err != nil || !created || b.Attempt != 2 {
		t.Fatal(b, err)
	}
	a.Status = "failed"
	if err := s.UpdateWork(ctx, a); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ListWork(ctx, -1); err != nil || len(got) != 1 || got[0].ID != b.ID {
		t.Fatal(got, err)
	}
	if err := s.RemoveWork(ctx, a.Key, a.ID); !errors.Is(err, ErrWorkChanged) {
		t.Fatal(err)
	}
	if err := s.RemoveWork(ctx, a.Key, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateWork(ctx, a); !errors.Is(err, ErrWorkChanged) {
		t.Fatal(err)
	}
	if _, _, err := s.ReserveWork(ctx, WorkAttempt{Work: Work{Key: a.Key}}, "", 2); !errors.Is(err, ErrWorkLimit) {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec("UPDATE work SET started=? WHERE id=?", time.Now().Add(-25*time.Hour).UnixMilli(), a.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ReserveWork(ctx, WorkAttempt{Work: Work{Key: a.Key}}, "", 2); err != nil || !ok {
		t.Fatal(err)
	}
}

// A key that was removed and used again starts to count at 1 again, once its old rows are gone.
func TestReceiptWithTakenNumber(t *testing.T) {
	s, _ := fresh(t)
	old, _, err := s.ReserveWork(ctx, WorkAttempt{Work: Work{Key: "k"}}, "", 5)
	if err != nil {
		t.Fatal(err)
	}
	receipt := old
	receipt.ID = NewID()
	if err = s.AdoptWork(ctx, receipt); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Work(ctx, "k"); err != nil || got.ID != receipt.ID {
		t.Fatal(got, err)
	}
	if err = s.RemoveWork(ctx, "k", receipt.ID); err != nil {
		t.Fatal(err)
	}
	if got, _, err := s.ReserveWork(ctx, old, "", 5); err != nil || got.ID != old.ID { // its machine came back
		t.Fatal(got, err)
	}
	if err = s.RemoveWork(ctx, "k", old.ID); err != nil {
		t.Fatal(err)
	}
}

func TestBackupBeforeWork(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "artifacts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = migrateTo(db, 4); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TRIGGER extra AFTER INSERT ON settings BEGIN SELECT 1; END"); err != nil {
		t.Fatal(err)
	}
	if err = InspectCopy(ctx, dir, nil); err == nil {
		t.Fatal("accepted an altered old schema")
	}
	if _, err = db.Exec("DROP TRIGGER extra"); err != nil {
		t.Fatal(err)
	}
	if err = InspectCopy(ctx, dir, nil); err != nil {
		t.Fatal(err)
	}
	var version int
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 4 {
		t.Fatal(version, err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = Restored(ctx, dir, "one"); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, _, err = s.ReserveWork(ctx, WorkAttempt{Work: Work{Key: "restored"}}, "", 20); err != nil {
		t.Fatal(err)
	}
}
