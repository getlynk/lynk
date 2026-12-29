package machine

import (
	"io"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
)

func TestUpdateWaitsForSites(t *testing.T) {
	before := siteWait
	t.Cleanup(func() { siteWait = before })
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
	time.AfterFunc(time.Second, func() { first(); close(done) })
	update, e := afterSites(c, n)
	if e != nil || time.Since(start) < time.Second {
		t.Fatal("did not wait", e)
	}
	<-done
	update()
	end := publish()
	defer end()
	siteWait = time.Second
	if _, e := afterSites(c, n); e != errSites {
		t.Fatal(e)
	}
}
