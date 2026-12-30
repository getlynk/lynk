package machines

import (
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	install = "curl -fsSL https://github.com/getlynk/lynk/releases/latest/download/install | sh"
	hubName = "attic.tail0test.ts.net"
)

func TestMachines(t *testing.T) {
	if testing.Short() || os.Getenv("LYNK_MACHINES") == "" {
		t.Skip("set LYNK_MACHINES=1 to start two machines in Docker")
	}
	start := time.Now()
	w := newWorld(t)
	one, two := &machine{w, "attic"}, &machine{w, "cellar"}
	if os.Getenv("LYNK_MACHINES") != "again" {
		internet := w.docker("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", w.prefix+"internet")
		var wait sync.WaitGroup
		var failed [2]error
		for i, m := range []*machine{one, two} {
			wait.Go(func() { failed[i] = m.create(internet) })
		}
		wait.Wait()
		if err := errors.Join(failed[:]...); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("preparation and boot took %s", time.Since(start).Round(time.Millisecond))
	for _, part := range []struct {
		name string
		walk func(one, two *machine)
	}{
		{"install_and_join", installAndJoin},
		{"site", site},
		{"update_and_back", updateAndBack},
		{"uninstall", uninstall},
	} {
		if !t.Run(part.name, func(t *testing.T) { // what fails in a part ends that part
			before := w.t
			w.t = t
			defer func() { w.t = before }()
			part.walk(one, two)
		}) {
			t.FailNow() // the next part would start from something half done
		}
	}
}

func (m *machine) setup(line string, wants ...string) {
	m.t.Helper()
	term := m.terminal()
	defer term.close()
	term.send(line + "\n")
	for {
		text := term.expect(`\[Y/n\] $|leave it for later\. $|\$ $`, time.Minute)
		if strings.HasSuffix(text, "$ ") {
			for _, want := range wants {
				if !strings.Contains(text, want) {
					m.t.Fatalf("%s: setup lacks %q:\n%s", m.name, want, text)
				}
			}
			return
		}
		if strings.Contains(text, "docker —") || strings.Contains(text, "Docker engine —") {
			m.t.Fatal("setup offered to install Docker")
		}
		if strings.Contains(text, "HTTPS —") {
			m.docker("exec", m.at(), "curl", "-fsS", "https://login.tailscale.com/admin/dns/https")
		}
		if strings.Contains(text, "GitHub —") {
			term.send("n\n")
		} else {
			term.send("\n")
		}
	}
}

func installAndJoin(one, two *machine) {
	t := one.t
	one.setup(install, "done   Docker engine", "done   lynk\n", "done   lynk-gateway", "to do  GitHub", "The page is at https://"+hubName+":8445")
	one.until("the page", 30*time.Second, func() bool {
		out, _ := one.sh("curl -fsS https://" + hubName + ":8445/api/state")
		return strings.Contains(out, "Only this machine has your settings")
	})
	two.setup(install+" -s -- join "+hubName, "done   reach attic", "done   T3 link to attic", "done   network identity", "done   Docker engine", "The page is at https://"+hubName+":8445")
	for _, m := range []*machine{one, two} {
		m.docker("exec", m.at(), "touch", "/home/sam/.t3/userdata/signed-in")
	}
	for _, m := range []*machine{one, two} {
		if out := m.do(3, "lynk machine doctor"); strings.Count(out, "to do") != 2 || strings.Count(out, "GitHub") != 2 {
			t.Fatal(out)
		}
	}
	one.until("cellar to report to attic", 30*time.Second, func() bool {
		_, code := one.sh(`lynk machine list | grep -Eq "^cellar +online +v0[.]1[.]0 +[0-9]"`)
		return code == 0
	})
	if out := two.do(3, "lynk admin status"); !strings.Contains(out, "To fix") || !strings.Contains(out, "lynk running") || !strings.Contains(out, "Hub attic · here cellar") {
		t.Fatal(out)
	}
}

const checkSite = `test "$(curl -fsS https://cellar.tail0test.ts.net:8500/)" = `

func site(_, two *machine) {
	two.do(0, "mkdir -p hello && echo one > hello/index.html && lynk site publish hello ~/hello --on cellar && "+checkSite+"one")
	two.do(0, "echo two > hello/index.html && lynk site publish hello ~/hello && "+checkSite+"two")
}

func runs(m *machine, version string) {
	m.t.Helper()
	m.do(0, `test "$(lynk --version)" = "lynk `+version+`"`)
	m.until(version+" in both services on "+m.name, 20*time.Second, func() bool {
		_, code := m.sh(`for unit in lynk lynk-gateway; do
systemctl --user is-active --quiet "$unit" || exit 1
pid=$(systemctl --user show "$unit" -p MainPID --value)
test "$(/proc/$pid/exe --version)" = "lynk ` + version + `" || exit 1
done`)
		return code == 0
	})
}

func updateAndBack(one, two *machine) {
	if os.Getenv("LYNK_MACHINES") == "again" {
		for _, m := range []*machine{one, two} {
			if strings.TrimSpace(m.do(0, "lynk --version")) == "lynk v0.1.1" {
				m.do(0, "lynk admin update --back")
			}
		}
	}
	runs(one, "v0.1.0")
	runs(two, "v0.1.0")
	one.latest("v0.1.1")
	one.do(0, "lynk admin update --all")
	runs(one, "v0.1.1")
	runs(two, "v0.1.1")
	two.do(0, checkSite+"two")
	two.do(0, "lynk admin update --back")
	runs(two, "v0.1.0")
	two.do(0, checkSite+"two")
}

func gone(m *machine) {
	m.t.Helper()
	m.until("uninstall on "+m.name, 15*time.Second, func() bool {
		left := m.do(0, `pgrep -x lynk
units=$(systemctl --user list-unit-files --no-legend) || exit 1
echo "$units" | grep '^lynk'
ls ~/.local/bin | grep lynk
find ~/.config/systemd/user ~/.claude ~/.codex ~/.gemini ~/.agents ~/.local/bin -type l -lname '*lynk*' 2>/dev/null
true`)
		return left == ""
	})
}

func uninstall(_, two *machine) {
	t := two.t
	out := two.do(0, "lynk admin uninstall --force")
	t.Log(out)
	gone(two)
	for _, folder := range []string{"/.config/lynk", "/.local/share/lynk", "/.local/state/lynk"} {
		two.do(0, "[ -d ~"+folder+" ]")
		if !strings.Contains(out, folder) {
			t.Errorf("does not name %s", folder)
		}
	}
}
