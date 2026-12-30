package machine

import (
	"io"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
)

func TestUpdateWaitsForSites(t *testing.T) {
	before, poll := siteWait, sitePoll
	sitePoll = time.Millisecond
	const hold = 20 * time.Millisecond
	t.Cleanup(func() { siteWait, sitePoll = before, poll })
	n := &node.Node{Home: t.TempDir()}
	c := &cli.Ctx{Context: t.Context(), Node: n, Out: io.Discard, Log: io.Discard}
	publish := func() func() {
		end, e := SiteOperation(n, false)
		if e != nil {
			t.Fatal(e)
		}
		return end
	}
	first := publish()
	start, done := time.Now(), make(chan struct{})
	time.AfterFunc(hold, func() { first(); close(done) })
	update, e := afterSites(c, n)
	if e != nil || time.Since(start) < hold {
		t.Fatal("did not wait", e)
	}
	<-done
	update()
	end := publish()
	defer end()
	siteWait = hold
	if _, e := afterSites(c, n); e != errSites {
		t.Fatal(e)
	}
}
