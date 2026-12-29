package hook

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

func testQueue(t *testing.T, n *node.Node) *queue {
	t.Helper()
	q, err := openQueue(n)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { q.Close() })
	return q
}

func put(q *queue, h settings.Hook, id string) error {
	tx, err := q.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return q.enqueue(tx, h, Delivery{Hook: h.ID, ID: id, Body: []byte(id)})
}

func TestLatestAndReceipts(t *testing.T) {
	q := testQueue(t, &node.Node{Home: t.TempDir()})
	h := settings.Hook{Name: "ship", ID: randomID(), Queue: "latest"}
	for _, id := range []string{"first", "second", "first"} {
		if err := put(q, h, id); err != nil {
			t.Fatal(err)
		}
	}
	r, d, err := q.claim(h.ID)
	if err != nil || d.ID != "second" || r.Try != 1 {
		t.Fatal(r, err)
	}
	for _, id := range []string{"third", "fourth", "second"} {
		if err := put(q, h, id); err != nil {
			t.Fatal(err)
		}
	}
	s, err := q.state(h.ID)
	if err != nil || s.Waiting != 1 || s.Running == nil || s.Running.ID != r.ID {
		t.Fatal(s, err)
	}
	if got, err := q.export(h.ID); err != nil || got != nil {
		t.Fatal("transferred a queue with work left")
	}
	r.End = time.Now()
	if _, err = q.finish(h, r); err != nil {
		t.Fatal(err)
	}
	r, d, err = q.claim(h.ID)
	if err != nil || d.ID != "fourth" {
		t.Fatal(r, err)
	}
	r.End = time.Now()
	if _, err = q.finish(h, r); err != nil {
		t.Fatal(err)
	}
	got, err := q.export(h.ID)
	if err != nil || len(got.Seen) != 4 {
		t.Fatal("lost receipts", err)
	}
	if _, err = q.Exec("UPDATE seen SET expires=0 WHERE delivery='first'"); err != nil {
		t.Fatal(err)
	}
	if err := put(q, h, "first"); err != nil {
		t.Fatal(err)
	}
	if s, err = q.state(h.ID); err != nil || s.Waiting != 1 {
		t.Fatal("expired receipt", s, err)
	}
}

func TestCapacityAndRollback(t *testing.T) {
	q := testQueue(t, &node.Node{Home: t.TempDir()})
	h := settings.Hook{ID: randomID()}
	if err := put(q, h, "one"); err != nil {
		t.Fatal(err)
	}
	_, err := q.Exec(`WITH RECURSIVE numbers(x) AS (SELECT 2 UNION ALL SELECT x+1 FROM numbers WHERE x<?)
 INSERT INTO runs(hook,id,delivery,via,arrived,header,again) SELECT ?,x,x,'',0,'{}','' FROM numbers`, maxWaiting, h.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = put(q, h, "one"); err != nil {
		t.Fatal("duplicate when full", err)
	}
	if err = put(q, h, "next"); !errors.Is(err, ErrLater) {
		t.Fatal("over count", err)
	}
	if _, err = q.Exec("DELETE FROM runs WHERE delivery!='one'"); err != nil {
		t.Fatal(err)
	}
	if _, err = q.Exec("UPDATE runs SET logsize=?", maxBytes); err != nil {
		t.Fatal(err)
	}
	if err = put(q, h, "next"); !errors.Is(err, ErrLater) {
		t.Fatal("over size", err)
	}
	h.Paused = true
	if err = put(q, h, "one"); !errors.Is(err, ErrLater) {
		t.Fatal("paused", err)
	}
	h.Paused = false
	if _, err = q.Exec("UPDATE runs SET logsize=0"); err != nil {
		t.Fatal(err)
	}
	if err = put(q, h, "next"); err != nil {
		t.Fatal(err)
	}
	if s, err := q.state(h.ID); err != nil || s.Waiting != 2 {
		t.Fatal("refused delivery left a receipt", s, err)
	}
}

// A hook at its limit makes room by itself, or nothing would ever run again.
func TestRoomFromFinishedRuns(t *testing.T) {
	q := testQueue(t, &node.Node{Home: t.TempDir()})
	h := settings.Hook{ID: randomID(), OnFail: "nothing"}
	var ids []string
	for _, id := range []string{"one", "two"} {
		if err := put(q, h, id); err != nil {
			t.Fatal(err)
		}
		r, _, err := q.claim(h.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(q.log(r.ID), nil, 0600); err != nil {
			t.Fatal(err)
		}
		r.End = time.Now()
		if _, err = q.finish(h, r); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	if _, err := q.Exec("UPDATE runs SET logsize=?", maxBytes/2); err != nil {
		t.Fatal(err)
	}
	if err := put(q, h, "next"); err != nil {
		t.Fatal("finished runs shut the hook", err)
	}
	s, err := q.state(h.ID)
	if err != nil || s.Waiting != 1 || len(s.Last) != 1 || s.Last[0].ID != ids[1] {
		t.Fatal("removed the wrong run", err, s)
	}
	if _, err := os.Stat(q.log(ids[0])); !os.IsNotExist(err) {
		t.Fatal("the output of a removed run is still there")
	}
	if _, err := os.Stat(q.log(ids[1])); err != nil {
		t.Fatal(err)
	}
}

func TestReceiptOutlivesHistory(t *testing.T) {
	q := testQueue(t, &node.Node{Home: t.TempDir()})
	h := settings.Hook{ID: randomID()}
	var oldest string
	for i := range keepRuns + 1 {
		if err := put(q, h, fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
		r, _, err := q.claim(h.ID)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			oldest = q.log(r.ID)
			if err = os.WriteFile(oldest, nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		r.End = time.Now()
		if _, err = q.finish(h, r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(oldest); !os.IsNotExist(err) {
		t.Fatal("kept an old log")
	}
	if err := put(q, h, "0"); err != nil {
		t.Fatal(err)
	}
	if s, err := q.state(h.ID); err != nil || len(s.Last) != keepRuns || s.Waiting != 0 {
		t.Fatal("forgot a receipt", err)
	}
}

func TestOnly(t *testing.T) {
	headers := map[string]string{"X-GitHub-Event": "push"}
	body := []byte(`{"event":{"tag":"refs/tags/a/b","ok":true,"n":1.20}}`)
	if ok, why := Match([]string{"header.x-GITHUB-event=p*", "event.tag=refs/*/a/*", "event.n=1.20", "event.ok=true"}, headers, body); !ok {
		t.Fatal(why)
	}
	for _, rule := range []string{"event.n=1.2", "missing=*", "event.tag=*outside*", "event.ok=true*true", "header.missing=*"} {
		if ok, why := Match([]string{rule}, headers, body); ok || why == "" || strings.Contains(why, "outside") {
			t.Error("bad match", rule)
		}
	}
}
