package machine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/t3"
	"golang.org/x/term"
)

type guide struct {
	c         *cli.Ctx
	terminal  bool
	connected func() error // asked once Tailscale works: is there any use in going on?
}

func newGuide(c *cli.Ctx) guide {
	f, ok := c.In.(*os.File)
	return guide{c: c, terminal: ok && !c.JSON && !c.Has("--yes") && term.IsTerminal(int(f.Fd()))}
}

// line reads one answer. It takes no more than that from the terminal, because the next command may want the rest, and
// Ctrl-C does not have to wait for Enter.
func (g guide) line() (string, error) {
	type answer struct {
		text string
		err  error
	}
	got := make(chan answer, 1)
	go func() {
		var text []byte
		b := make([]byte, 1)
		for {
			n, err := g.c.In.Read(b)
			if n == 1 && b[0] != '\n' {
				text = append(text, b[0])
			}
			if err != nil || n == 1 && b[0] == '\n' {
				got <- answer{strings.TrimSpace(string(text)), err}
				return
			}
		}
	}()
	select {
	case a := <-got:
		return a.text, a.err
	case <-g.c.Done():
		return "", g.c.Err()
	}
}
func (g guide) ask(question string, yes bool) bool {
	prompt := "[y/N]"
	if yes {
		prompt = "[Y/n]"
	}
	for g.c.Err() == nil {
		fmt.Fprintf(g.c.Log, "%s %s ", question, prompt)
		s, err := g.line()
		if err != nil {
			g.c.Note("")
			return false
		}
		switch strings.ToLower(s) {
		case "":
			return yes
		case "y", "yes":
			return true
		case "n", "no":
			return false
		}
		g.c.Note("Type y or n, or press Enter for the one in capitals.")
	}
	return false
}

type task struct {
	name, why, command string
	check              func() bool
	unattended         bool
	after              string // a step that must be done before this one makes sense
}

func (l checklist) done(name string) bool {
	return slices.ContainsFunc(l, func(s step) bool { return s.Name == name && s.Done })
}

func (g guide) run(t task, before checklist) step {
	s := step{Name: t.name, Why: t.why, Command: t.command, Unattended: t.unattended, Done: (g.c == nil || g.c.Err() == nil) && t.check()}
	if s.Done || g.c != nil && g.c.Err() != nil {
		return s
	}
	s.Do = t.command
	if t.after != "" && !before.done(t.after) {
		s.Do = "first " + t.after + ", then " + t.command
		return s
	}
	browser := strings.HasPrefix(t.command, "https://") || strings.HasPrefix(t.command, "Open ") || strings.HasPrefix(t.command, "Turn ")
	if g.terminal {
		g.c.Note("\n%s — %s\n  %s", t.name, t.why, t.command)
		if browser {
			fmt.Fprint(g.c.Log, "Press Enter when it is done, or to leave it for later. ")
			if _, err := g.line(); err != nil {
				g.c.Note("")
				return s
			}
			for range 4 { // it can take a moment to arrive here
				if s.Done = t.check(); s.Done || g.c.Err() != nil {
					break
				}
				time.Sleep(patience)
			}
			if !s.Done {
				g.c.Note("LYNK does not see it yet. It stays on the list.")
			}
		} else if !g.ask("Run it now?", true) {
			return s
		}
	} else if g.c == nil || !g.c.Has("--yes") || !t.unattended {
		return s
	}
	if !browser {
		// Commands come only from the fixed list below. Never interpolate settings or user input.
		cmd := exec.CommandContext(g.c, "sh", "-c", t.command)
		if t.command == "tailscale up" {
			cmd = node.Tailscale(g.c, "up")
		}
		if t.command == "t3 service install" && !installed("t3") {
			if status, _ := t3.Look(g.c, g.c.Node); filepath.IsAbs(status.Program) {
				cmd = exec.CommandContext(g.c, status.Program, "service", "install")
			}
		}
		cmd.Stdout, cmd.Stderr = g.c.Log, g.c.Log
		if g.terminal {
			cmd.Stdin, cmd.Stdout = g.c.In, g.c.Out
		}
		err := cmd.Run()
		if s.Done = g.c.Err() == nil && t.check(); !s.Done && g.c.Err() == nil {
			if err != nil {
				g.c.Note("%s did not finish: %s. It stays on the list.", t.name, err)
			} else if g.terminal {
				g.c.Note("LYNK does not see it yet. It stays on the list.")
			}
		}
	}
	if s.Done {
		s.Do = ""
	}
	return s
}

// patience is short in tests.
var patience = time.Second

func installed(name string) bool { _, e := exec.LookPath(name); return e == nil }
func installCommand(name string) (string, bool) {
	if runtime.GOOS == "darwin" {
		if !installed("brew") {
			return map[string]string{"tailscale": "https://tailscale.com/download/mac", "git": "xcode-select --install", "gh": "https://cli.github.com/", "docker": "https://docs.docker.com/desktop/setup/install/mac-install/"}[name], false
		}
		switch name {
		case "tailscale":
			return "brew install --cask tailscale-app", false
		case "docker":
			return "brew install --cask docker-desktop", false
		}
		return "brew install " + name, false
	}
	if name == "tailscale" {
		return "curl -fsSL https://tailscale.com/install.sh | sh", false
	}
	if installed("pacman") {
		return "sudo pacman -S --needed --noconfirm " + map[string]string{"git": "git", "gh": "github-cli", "docker": "docker docker-compose docker-buildx"}[name], false
	}
	if name == "docker" { // the packages of the distributions often lack Compose
		return "curl -fsSL https://get.docker.com | sh", false
	}
	if installed("apt-get") { // a fresh server has no package lists yet
		return "sudo apt-get update -q && sudo apt-get install -y " + name, false
	}
	if installed("dnf") {
		return "sudo dnf install -y " + name, false
	}
	return map[string]string{"git": "https://git-scm.com/install/linux", "gh": "https://cli.github.com/"}[name], false
}
func needsDocker(m settings.Machine) bool {
	for _, k := range []string{"sites", "databases"} {
		mode := m.Groups[k]
		if slices.Contains([]string{"allow", "prefer"}, mode) || m.AlwaysOn && (mode == "" || mode == "auto") {
			return true
		}
	}
	return false
}
func prerequisites(ctx context.Context, n *node.Node, m settings.Machine, g guide) (checklist, error) {
	var l checklist
	add := func(t task) { l = append(l, g.run(t, l)) }
	install := func(k, why string) {
		cmd, auto := installCommand(k)
		if k == "git" {
			add(task{k, why, cmd, func() bool { return gitAvailable(ctx) }, auto, ""})
			return
		}
		if k == "tailscale" {
			add(task{k, why, cmd, func() bool { return node.Tailscale(ctx).Err == nil }, auto, ""})
			return
		}
		add(task{k, why, cmd, func() bool { return installed(k) }, auto, ""})
	}
	install("tailscale", "Tailscale connects your computers privately.")
	up := "sudo tailscale up --operator=$USER"
	if runtime.GOOS == "darwin" {
		up = "tailscale up"
	}
	add(task{"Tailscale sign-in", "Sign in to put this computer on your network.", up, func() bool { return tailscale(ctx).ready() }, false, "tailscale"})
	if runtime.GOOS == "linux" {
		add(task{"Tailscale operator", "LYNK needs permission to get certificates without a password.", "sudo tailscale set --operator=$USER", func() bool {
			var p struct{ OperatorUser string }
			v, _ := probe(ctx, "tailscale", "debug", "prefs")
			_ = json.Unmarshal([]byte(v), &p)
			u, _ := user.Current()
			return os.Getuid() == 0 || u != nil && u.Username == p.OperatorUser
		}, false, "Tailscale sign-in"})
	}
	add(task{"HTTPS", "Browsers trust the page once Tailscale gives it a certificate. Sign in, scroll to HTTPS Certificates and enable them.", "https://login.tailscale.com/admin/dns", func() bool { return len(tailscale(ctx).CertDomains) > 0 }, false, "Tailscale sign-in"})
	if g.connected != nil && l.done("Tailscale sign-in") {
		if e := g.connected(); e != nil {
			return l, e
		}
	}
	install("git", "Git keeps the settings history and checks out projects.")
	install("gh", "The GitHub CLI gives Git access to your GitHub projects.")
	add(task{"GitHub", "Sign in so this computer can fetch your private repositories.", "gh auth login", func() bool { _, ok := probe(ctx, "gh", "auth", "status", "--hostname", "github.com"); return ok }, false, "gh"})
	if runtime.GOOS == "linux" {
		const sudo = "sudo loginctl enable-linger $USER" // over SSH the question for a password may have nobody to answer it
		linger := sudo
		if !g.terminal {
			linger = "loginctl --no-ask-password enable-linger $USER"
		}
		add(task{"lingering", "Lingering keeps your services running after you log out.", linger, func() bool {
			v, _ := probe(ctx, "loginctl", "show-user", fmt.Sprint(os.Getuid()), "-p", "Linger", "--value")
			return v == "yes"
		}, true, ""})
		if last := &l[len(l)-1]; !last.Done {
			last.Do, last.Command = sudo, sudo
		}
	}
	var cached *t3.Status
	status := func() t3.Status {
		if cached == nil || g.c != nil {
			s, _ := t3.Look(ctx, n)
			cached = &s
		}
		return *cached
	}
	add(task{"T3 Code", "T3 Code runs your agents.", "curl -fsSL https://t3.codes/install.sh | sh", func() bool { return installed("t3") || status().Installed }, true, ""})
	add(task{"T3 service", "The background service keeps T3 available after this terminal closes.", "t3 service install", func() bool { return status().Running }, true, "T3 Code"})
	add(task{"agent sign-in", "T3 needs one signed-in agent to start a thread.", "Open T3 Code → Settings → Providers and set up one agent, or sign in here with codex or claude.", func() bool {
		for _, v := range status().Agents {
			if v == "ready" {
				return true
			}
		}
		return false
	}, false, "T3 service"})
	if needsDocker(m) {
		install("docker", "Sites and development databases run in Docker.")
		why, start := "LYNK needs access to a running Docker engine.", "open -a Docker"
		if runtime.GOOS == "linux" {
			start = "sudo systemctl enable --now docker && sudo usermod -aG docker $USER"
			if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
				why += " This also restarts the services of your account, T3 Code among them, because access begins with a new sign-in."
				start += " && sudo systemctl restart user@$(id -u)"
			} else {
				why += " Restart this computer once afterwards, because access begins with a new sign-in."
			}
		}
		add(task{"Docker engine", why, start, func() bool { return dockerTool(ctx, n).OK || dockerInServices(ctx, n) }, false, "docker"})
	}
	if m.AlwaysOn {
		cmd := "Turn off automatic sleep in power settings. On a laptop, also set HandleLidSwitch=ignore in logind.conf."
		if runtime.GOOS == "darwin" {
			cmd = "sudo pmset -a sleep 0"
		}
		add(task{"stay awake", "This computer must stay awake to host work.", cmd, func() bool { var f Facts; new(sampler).system(ctx, &f, true); return f.Awake }, false, ""})
		if runtime.GOOS == "darwin" {
			add(macLogin(ctx))
		}
	}
	return l, nil
}
