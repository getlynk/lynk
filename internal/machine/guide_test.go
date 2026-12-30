package machine

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
)

func isolated(t *testing.T) string {
	old := patience
	t.Cleanup(func() { patience = old })
	patience = time.Millisecond
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir)
	if e := os.Symlink("/bin/sh", dir+"/sh"); e != nil {
		t.Fatal(e)
	}
	return dir
}
func TestFirstChoices(t *testing.T) {
	t.Run("unattended setup", func(t *testing.T) {
		h := isolated(t)
		for _, name := range []string{"sudo", "tailscale", "git", "gh", "t3", "loginctl", "curl", "brew", "apt-get"} {
			fake(t, name, `echo "${0##*/} $*" >> "$HOME/actions"
exit 1`)
		}
		n := &node.Node{Home: h}
		for _, yes := range []bool{false, true} {
			args := []string{"machine", "setup", "--json"}
			if yes {
				args = append(args, "--yes")
			}
			code, _ := command(t, n, "", args...)
			if code != 3 {
				t.Fatal(code)
			}
			b, _ := os.ReadFile(h + "/actions")
			s := string(b)
			if strings.Contains(s, "sudo ") || strings.Contains(s, "gh auth login") || strings.Contains(s, "tailscale up") || strings.Contains(s, "curl ") || strings.Contains(s, "brew install") {
				t.Fatal("ran a privileged or interactive command")
			}
			if strings.Contains(s, "t3 service install") != yes {
				t.Fatal("unattended flag ignored")
			}
		}
		if _, e := os.Stat(n.Config("node.json")); !os.IsNotExist(e) {
			t.Fatal("identity created before sign-in")
		}
	})
	gitPath, e := exec.LookPath("git")
	if e != nil {
		t.Fatal(e)
	}
	home := isolated(t)
	t.Setenv("LYNK_HOME", home)
	t.Setenv("LYNK_PROGRAM", home+"/open")
	if e = os.Symlink(gitPath, home+"/git"); e != nil {
		t.Fatal(e)
	}
	for _, k := range []string{"gh", "t3", "systemctl", "launchctl", "loginctl", "brew", "curl", "sudo"} {
		fake(t, k, "exit 1")
	}
	fake(t, "tailscale", `if [ "$1" = status ] && [ -f "$HOME/signed-in" ];then echo '{"BackendState":"Running","CertDomains":["one.example.ts.net"],"Self":{"DNSName":"one.example.ts.net.","ID":"device","TailscaleIPs":["100.64.2.1"]}}';fi`)
	commands := cli.Commands(Commands())
	commands.Find("machine", "setup").Run = func(c *cli.Ctx) error { return runSetup(c, guide{c: c, terminal: true}) }
	for i := range 2 {
		if i == 1 {
			if e = os.WriteFile(home+"/signed-in", nil, 0600); e != nil {
				t.Fatal(e)
			}
		}
		var out bytes.Buffer
		code := commands.Main(t.Context(), []string{"machine", "setup"}, strings.NewReader(strings.Repeat("n\n", 25)), &out, &out)
		if code != 3 || strings.Contains(out.String(), "Is this computer always on?") != (i == 0) || strings.Contains(out.String(), "may an agent look") != (i == 0) || !strings.Contains(out.String(), "lynk admin telemetry off") {
			t.Fatal("setup did not remember first answers", i, code)
		}
	}
	n, e := node.OpenAt(home)
	if e != nil || n.Me().AlwaysOn || !n.Settings().Network().Agents.Off {
		t.Fatal("first choices lost", e)
	}
}
