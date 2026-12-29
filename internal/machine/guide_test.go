package machine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

func isolated(t *testing.T) string {
	patience = time.Millisecond
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir)
	if e := os.Symlink("/bin/sh", dir+"/sh"); e != nil {
		t.Fatal(e)
	}
	return dir
}
func TestGuide(t *testing.T) {
	dir := isolated(t)
	fake(t, "touch-ready", `: > "$HOME/ready"`)
	fake(t, "sudo", `echo "$*" >> "$HOME/ran"
echo "terminal output"
echo "terminal error" >&2
exit 1`)
	var out, log bytes.Buffer
	c := &cli.Ctx{Context: t.Context(), In: strings.NewReader("n\n"), Out: &out, Log: &log}
	g := guide{c: c, terminal: true}
	task1 := task{"test", "Needed for testing.", "sudo example", func() bool { return false }, false, ""}
	if g.run(task1, nil).Done || !strings.Contains(log.String(), "sudo example\nRun it now? [Y/n] ") {
		t.Fatal(log.String())
	}
	if _, e := os.Stat(dir + "/ran"); !os.IsNotExist(e) {
		t.Fatal("ran without consent")
	}
	c.In = strings.NewReader("\n")
	if g.run(task1, nil).Done || !strings.Contains(out.String(), "terminal output") || !strings.Contains(log.String(), "terminal error") {
		t.Fatal("terminal not connected")
	}
	checks := 0
	c.In = strings.NewReader("\n")
	if !g.run(task{"HTTPS", "Enable certificates.", "https://login.tailscale.com/admin/dns", func() bool { checks++; return checks == 2 }, false, ""}, nil).Done {
		t.Fatal("no recheck")
	}
	c.In = strings.NewReader("yes\n")
	if !g.run(task{"test", "Test a repair.", "touch-ready", func() bool { _, e := os.Stat(dir + "/ready"); return e == nil }, false, ""}, nil).Done {
		t.Fatal("did not continue after failure")
	}
}
func TestUnattended(t *testing.T) {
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
}
func TestSettingsPipe(t *testing.T) {
	w := testnet.New(t, "one")
	n := w.Node["one"]
	t.Setenv("LYNK_HOME", n.Home)
	in, out, e := os.Pipe()
	if e != nil {
		t.Fatal(e)
	}
	defer in.Close()
	defer out.Close()
	result := make(chan int, 1)
	var text bytes.Buffer
	go func() {
		result <- cli.Commands(Commands()).Main(t.Context(), []string{"admin", "settings", "network.yaml"}, in, &text, &text)
	}()
	select {
	case code := <-result:
		if code != 0 || text.String() != n.Settings().Data["network.yaml"] {
			t.Fatal("did not read settings")
		}
	case <-time.After(time.Second):
		t.Fatal("read from stdin")
	}
}
func TestDoctorThresholds(t *testing.T) {
	ms := []settings.Machine{{Name: "hub", AlwaysOn: true}, {Name: "server", AlwaysOn: true}, {Name: "laptop"}}
	now := time.Now()
	looks := map[string]node.Look{"hub": {Version: "v1.2.0"}}
	state, problems := delays{}.observe(ms, looks, now)
	if len(problems) > 0 || len(state) != 1 {
		t.Fatal(state, problems)
	}
	_, problems = state.observe(ms, looks, now.Add(299*time.Second))
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	_, problems = state.observe(ms, looks, now.Add(5*time.Minute))
	if len(problems) != 1 || problems["away/server"].What == "" {
		t.Fatal(problems)
	}
	looks["server"] = node.Look{Version: "v1.1.0"}
	state, problems = state.observe(ms, looks, now)
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	_, problems = state.observe(ms, looks, now.Add(23*time.Hour))
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	_, problems = state.observe(ms, looks, now.Add(25*time.Hour))
	if len(problems) != 1 || problems["behind/server"].What == "" {
		t.Fatal(problems)
	}
	looks["server"] = looks["hub"]
	state, problems = state.observe(ms, looks, now.Add(26*time.Hour))
	if len(state)+len(problems) != 0 {
		t.Fatal("did not recover")
	}
	for _, name := range []string{"T3 link to laptop", "agent sign-in", "GitHub", "reach server", "version with server", "settings with server", "stay awake", "agent instructions"} {
		if urgent(step{Name: name}) {
			t.Fatal(name)
		}
	}
	for _, name := range []string{"disk", "lynk", "lynk-gateway", "clock with server", "page certificate"} {
		if !urgent(step{Name: name}) || urgent(step{Name: name, Done: true}) {
			t.Fatal(name)
		}
	}
}
func TestCleanExceptions(t *testing.T) {
	w := testnet.New(t, "one")
	d := w.Start("one", nil)
	if code, _ := command(t, d.Node, "", "machine", "set", "one", "--keep", "iamges"); code == 0 {
		t.Fatal("unknown keep word")
	}
	if !keptPath(d.Home, filepath.Join(d.Home, "code/prj"), []string{"~/code/prj/a"}) || keptPath(d.Home, filepath.Join(d.Home, "code/prj2"), []string{"code/prj"}) {
		t.Fatal("path boundary")
	}
	t.Setenv("HOME", d.Home)
	t.Setenv("PATH", t.TempDir())
	fake(t, "docker", `[ "$1" = info ] || exit 1`)
	for _, k := range []string{"docker", "images", "uv", "./code"} {
		// Change the local copy only. All cleanup calls are dry runs.
		f := d.Settings()
		m := d.Me()
		m.Keep = []string{k}
		f.Data = map[string]string{"machines/one.yaml": settings.Encode(m), "network.yaml": f.Data["network.yaml"]}
		h := t.TempDir()
		local := &node.Node{Home: h}
		if e := local.Become(d.Identity); e != nil {
			t.Fatal(e)
		}
		if e := node.WriteJSON(local.Data("settings.json"), f); e != nil {
			t.Fatal(e)
		}
		t.Setenv("HOME", h)
		_, s := command(t, local, "", "machine", "clean", "--dry-run")
		if strings.Contains(s, "docker builder prune") != (k != "docker") || strings.Contains(s, "docker image prune") != (k != "docker" && k != "images") {
			t.Fatalf("wrong plans for %s", k)
		}
	}
}

func TestFirstChoices(t *testing.T) {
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

func TestAnswers(t *testing.T) {
	var log bytes.Buffer
	in := strings.NewReader("yes please\nmaybe\nNO\n")
	c := &cli.Ctx{Context: t.Context(), In: in, Log: &log}
	if (guide{c: c, terminal: true}).ask("Go on?", true) || strings.Count(log.String(), "Go on?") != 3 || in.Len() != 0 {
		t.Fatal("took a wrong answer for a right one", log.String())
	}
	// Ctrl-C ends a question that nobody answers.
	silent, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	c = &cli.Ctx{Context: ctx, In: silent, Log: &log}
	if (guide{c: c, terminal: true}).ask("Go on?", true) {
		t.Fatal("went on after Ctrl-C")
	}
}
func TestNoHub(t *testing.T) {
	lost := noHub("attik.example.ts.net", &net.DNSError{IsNotFound: true}).Error()
	off := noHub("attic.example.ts.net", errors.New("timeout")).Error()
	if !strings.Contains(lost, "no attik in this") || !strings.Contains(off, "attic does not answer") {
		t.Fatal(lost, off)
	}
}
