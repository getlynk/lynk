package machine

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/testnet"
)

func TestWatchRetriesFailuresOnly(t *testing.T) {
	w := testnet.New(t, "one")
	d := w.Start("one", nil)
	if code, _ := command(t, d.Node, "", "machine", "set", "one", "--watch", "daily=reports-*"); code != 0 {
		t.Fatal("watch setup failed")
	}
	t.Setenv("MARK", d.Data("started"))
	t.Setenv("ASKED", d.Data("asked"))
	fake(t, "systemctl", `case "$2" in
 list-units) printf 'reports-good.service\nreports-skipped.service\nreports-failed.service\nother.service\n';;
 show) echo >> "$ASKED"; shift 4; for u;do
   echo LoadState=loaded
   case "$u" in
    reports-failed.service) if [ -f "$MARK" ];then echo ActiveState=activating;else echo ActiveState=failed; echo Result=exit-code;fi;;
    reports-skipped.service) echo ActiveState=inactive; echo Result=exec-condition;;
    *) echo ActiveState=active;;
   esac
   echo
  done;;
 start) echo "$3" > "$MARK";;
 esac`)
	memory := map[string]watching{}
	look := func() Watched {
		t.Helper()
		groups, e := watched(t.Context(), d.Node, memory, false)
		if e != nil || len(groups) != 1 {
			t.Fatal(groups, e)
		}
		return groups[0]
	}
	g := look()
	if g.OK || g.Count != 3 || g.Running != 1 || len(g.Down) != 1 || g.Down[0].Name != "reports-failed.service" {
		t.Fatal(g)
	}
	if b, _ := os.ReadFile(d.Data("asked")); len(b) != 1 {
		t.Fatal("asked systemd about each service by itself")
	}
	if e := node.WriteJSON(d.State("watched.json"), memory); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if code, out := command(t, d.Node, "", "machine", "watch", "hide", "daily"); code != 0 {
			t.Fatal(out)
		}
	}
	if !look().Hidden {
		t.Fatal("not hidden")
	}
	if code, _ := command(t, d.Node, "", "machine", "watch", "unhide", "daily"); code != 0 || look().Hidden {
		t.Fatal("still hidden")
	}
	for _, name := range []string{"reports-good", "other"} {
		if code, _ := command(t, d.Node, "", "machine", "watch", "run", name); code == 0 {
			t.Fatal("started a healthy or unwatched job")
		}
	}
	if code, out := command(t, d.Node, "", "machine", "watch", "run", "reports-failed"); code != 0 {
		t.Fatal(out)
	}
	b, _ := os.ReadFile(d.Data("started"))
	if strings.TrimSpace(string(b)) != "reports-failed.service" {
		t.Fatal("started wrong job")
	}
	// It starts again. That is no recovery yet, so the failure keeps its age.
	since := g.Down[0].Since
	if g = look(); g.OK || !g.Down[0].Since.Equal(since) {
		t.Fatal("a restart counted as a recovery")
	}
}

func TestProjectReport(t *testing.T) {
	w := testnet.New(t, "one")
	d := w.Start("one", nil)
	dir := t.TempDir()
	old := ProjectFolder
	defer func() { ProjectFolder = old }()
	ProjectFolder = func(_ *node.Node, name string) (string, error) {
		if name != "orchard" {
			return "", fmt.Errorf("asked for %s", name)
		}
		return dir, nil
	}
	fake(t, "systemctl", "exit 0")
	say := func(text string) {
		t.Helper()
		if e := os.WriteFile(filepath.Join(dir, "wrong.json"), []byte(text), 0600); e != nil {
			t.Fatal(e)
		}
	}
	if code, _ := command(t, d.Node, "", "machine", "set", "one", "--watch-report", "farm=cat wrong.json"); code == 0 {
		t.Fatal("a report for no group")
	}
	if code, out := command(t, d.Node, "", "machine", "set", "one", "--watch", "farm=farm-*", "--watch-project", "farm=orchard", "--watch-report", "farm=cat wrong.json"); code != 0 {
		t.Fatal(out)
	}
	memory := map[string]watching{}
	look := func(want ...string) Watched {
		t.Helper()
		groups, e := watched(t.Context(), d.Node, memory, true)
		if e != nil {
			t.Fatal(e)
		}
		var got []string
		for _, x := range groups[0].Down {
			got = append(got, x.Name)
		}
		if !slices.Equal(got, want) || groups[0].OK != (len(want) == 0) {
			t.Fatal(got, want)
		}
		return groups[0]
	}
	say(`[]`)
	look()
	say(`[{"name":"plums","what":"stopped by its own check","since":"2026-12-01T10:00:00Z"}]`)
	if g := look("plums"); g.Down[0].Since.Year() != 2026 || g.Down[0].Service {
		t.Fatal(g)
	}
	// A report that breaks is a problem of its own, and forgets nothing.
	say(`oops`)
	look("plums", "report")
	look("plums", "report")
	say(`[]`)
	look()
}

func TestOneMessageForWhatLasts(t *testing.T) {
	now := time.Now()
	m := watching{Since: map[string]time.Time{"a": now}}
	step := func(after time.Duration, news, solved bool, quiet ...string) {
		t.Helper()
		if a, b := m.tell(now.Add(after), quiet); a != news || b != solved {
			t.Fatal(after, a, b)
		}
	}
	step(30*time.Minute, false, false)
	step(2*time.Hour, false, false, "a")
	step(2*time.Hour, true, false)
	step(3*time.Hour, false, false)
	m.Since["b"] = now.Add(3 * time.Hour) // another one the same day waits
	step(9*time.Hour, false, false)
	delete(m.Since, "a")
	step(10*time.Hour, false, true)
	step(27*time.Hour, true, false)
	delete(m.Since, "b")
	step(28*time.Hour, false, true)
}

func TestMountedDisks(t *testing.T) {
	const table = `/dev/sda1 / ext4 rw 0 0
/dev/sdb1 /proc ext4 rw,relatime 0 0
/dev/sdb1 /dev ext4 rw 0 0
/dev/loop3 /sys squashfs ro 0 0
/dev/sdc1 /sys iso9660 ro,nosuid 0 0
nas:/photos /sys nfs rw 0 0
tmpfs /run tmpfs rw 0 0
`
	if got := mountedDisks(table, "/"); !slices.Equal(got, []string{"/proc"}) {
		t.Fatal(got)
	}
}
