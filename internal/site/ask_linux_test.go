package site

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/cli"
	"golang.org/x/sys/unix"
)

// Feed the terminal only after ReadPassword has switched echo off.
func TestAskSiteKeys(t *testing.T) {
	slow(t)
	master, e := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if e != nil {
		t.Skip("needs a terminal")
	}
	defer master.Close()
	must(t, unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0))
	id, e := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	must(t, e)
	slave, e := os.OpenFile(fmt.Sprintf("/dev/pts/%d", id), os.O_RDWR|unix.O_NOCTTY, 0)
	must(t, e)
	defer slave.Close()
	nw := setup(t)
	j := nw.hosts["two"].lock("demo")
	j.st.Keys = []KeyNeed{{Name: "A", Need: "required"}, {Name: "B", Need: "wanted"}}
	j.tell()
	j.unlock()
	var out bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- cli.Commands(Commands()).Main(t.Context(), []string{"site", "env", "demo", "--on", "two", "--ask"}, slave, &out, &out)
	}()
	nw.Wait("hidden key prompt", func() bool {
		opts, e := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
		return e == nil && opts.Lflag&unix.ECHO == 0
	})
	value := rand.Text()
	_, e = fmt.Fprintln(master, value+"\n")
	must(t, e)
	if <-done != 0 || strings.Contains(out.String(), value) || !strings.Contains(out.String(), "B, wanted") || string(fileBytes(j.path("env"))) != "A='"+value+"'\n" {
		t.Fatal("hidden key entry or skip failed")
	}
}
