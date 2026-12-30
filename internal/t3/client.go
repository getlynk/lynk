package t3

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"golang.org/x/net/websocket"
)

func program(n *node.Node) string {
	base := filepath.Join(n.Home, ".t3")
	paths := []string{filepath.Join(base, "bin/t3")}
	if p, err := exec.LookPath("t3"); err == nil {
		paths = append(paths, p)
	}
	versions, _ := filepath.Glob(filepath.Join(base, "runtime/versions/*/t3"))
	slices.SortFunc(versions, func(a, b string) int {
		aa, e := os.Stat(a)
		bb, f := os.Stat(b)
		if e != nil || f != nil {
			return 0
		}
		return bb.ModTime().Compare(aa.ModTime())
	})
	// The one that runs comes first: a newer one may be waiting for a restart.
	if v := runtimeAt(n).ServerVersion; v != "" {
		versions = append([]string{filepath.Join(base, "runtime/versions", v, "t3")}, versions...)
	}
	paths = append(paths, versions...)
	for _, dir := range []string{"/Applications", filepath.Join(n.Home, "Applications")} {
		for _, sub := range []string{"Resources/bin/t3", "Resources/t3", "MacOS/t3", "Resources/cli/t3", "Resources/app/bin/t3", "Resources/app.asar.unpacked/apps/server/bin/t3", "Resources/app.asar.unpacked/bin/t3"} {
			pp, _ := filepath.Glob(filepath.Join(dir, "T3*.app/Contents", sub))
			paths = append(paths, pp...)
		}
	}
	for _, p := range paths {
		if st, e := os.Stat(p); e == nil && st.Mode().IsRegular() && st.Mode()&0111 != 0 {
			return p
		}
	}
	return ""
}

func run(ctx context.Context, n *node.Node, input string, args ...string) ([]byte, error) {
	p := program(n)
	if p == "" {
		return nil, ErrNone
	}
	cmd := exec.CommandContext(ctx, p, args...)
	cmd.WaitDelay = time.Second
	cmd.Env = append(os.Environ(), "T3CODE_HOME="+filepath.Join(n.Home, ".t3"), "HOME="+n.Home)
	cmd.Stdin = strings.NewReader(input)
	b, err := cmd.Output()
	if err != nil {
		why := "check t3 status"
		if x := (*exec.ExitError)(nil); errors.As(err, &x) {
			if text := strings.TrimSpace(string(x.Stderr)); text != "" {
				// The reason is on the line after ERROR. What follows can be a dump that ends with a bracket.
				if _, after, ok := strings.Cut("\n"+text, "\nERROR\n"); ok {
					why, _, _ = strings.Cut(strings.TrimSpace(after), "\n")
				} else {
					why = strings.TrimSpace(text[strings.LastIndexByte(text, '\n')+1:])
				}
			}
		}
		return nil, fmt.Errorf("T3 Code could not run %s: %.200s", args[0], why)
	}
	return bytes.TrimSpace(b), nil
}

type runtimeInfo struct {
	Origin, ServerVersion string
	Port                  int
}

func runtimeAt(n *node.Node) runtimeInfo {
	var r runtimeInfo
	b, _ := os.ReadFile(data(n, "server-runtime.json"))
	_ = json.Unmarshal(b, &r)
	return r
}

// Port is where T3 Code answers on this machine, or 0.
func Port(n *node.Node) int { return runtimeAt(n).Port }

var (
	probeWait = 3 * time.Second
	usageWait = 12 * time.Second
)

func Look(ctx context.Context, n *node.Node) (Status, error) {
	p := program(n)
	if p == "" {
		return Status{}, ErrNone
	}
	r := runtimeAt(n)
	s := Status{Installed: true, Program: p, Environment: environment(n), Version: r.ServerVersion, Agents: map[string]string{}}
	if s.Version == "" {
		b, _ := run(ctx, n, "", "--version")
		s.Version = string(b)
	}
	probe, cancel := context.WithTimeout(ctx, probeWait)
	defer cancel()
	if r.Port > 0 {
		c, e := (&net.Dialer{}).DialContext(probe, "tcp", fmt.Sprintf("127.0.0.1:%d", r.Port))
		if e == nil {
			s.Running = true
			c.Close()
		}
	}
	if !s.Running {
		return s, ErrNone
	}
	usage, stop := context.WithTimeout(ctx, usageWait)
	defer stop()
	var limits struct{ Accounts []struct{ Driver string } }
	if b, e := run(usage, n, "", "usage", "limits"); e == nil && json.Unmarshal(b, &limits) == nil {
		for _, a := range limits.Accounts {
			if a.Driver != "" {
				s.Agents[a.Driver] = "ready"
			}
		}
	}
	for _, name := range []string{"codex", "claude"} {
		if s.Agents[name] != "" {
			continue
		}
		if _, err := exec.LookPath(name); err != nil {
			s.Agents[name] = "not on PATH"
			continue
		}
		args := []string{"auth", "status"}
		if name == "codex" {
			args[0] = "login"
		}
		check, finish := context.WithTimeout(ctx, probeWait)
		cmd := exec.CommandContext(check, name, args...)
		cmd.Env = append(os.Environ(), "HOME="+n.Home)
		err := cmd.Run()
		timedOut := check.Err() != nil
		finish()
		if err == nil {
			s.Agents[name] = "ready"
		} else {
			if timedOut || usage.Err() != nil {
				s.Agents[name] = "unknown"
			} else {
				s.Agents[name] = "check sign-in"
			}
		}
	}
	return s, nil
}

func access(ctx context.Context, n *node.Node, scopes ...string) (string, string, error) {
	r := runtimeAt(n)
	if r.Port <= 0 || r.Port > 65535 {
		return "", "", ErrNone
	}
	args := []string{"auth", "session", "issue", "--ttl", "1m", "--label", "LYNK", "--token-only", "--scope", "orchestration:read"}
	for _, s := range scopes {
		args = append(args, "--scope", s)
	}
	b, e := run(ctx, n, "", args...)
	if e != nil || len(b) == 0 {
		return "", "", ErrNone
	}
	return fmt.Sprintf("127.0.0.1:%d", r.Port), "Bearer " + string(b), nil
}

// EnsureProject registers a checkout of the owner. With LYNK's own project (own.go) it is all that LYNK puts into the
// person's list of projects. It supplies defaults on registration. Later syncs only upgrade
// LYNK's own setup and enforce a request to leave Git updates to the owner.
func EnsureProject(ctx context.Context, n *node.Node, p Project) error {
	return saveProject(ctx, n, p, true)
}

func saveProject(ctx context.Context, n *node.Node, p Project, sync bool) error {
	ps, all, e := projects(ctx, n)
	if e != nil {
		return e
	}
	var old Project
	for _, x := range ps {
		if filepath.Clean(x.Dir) == filepath.Clean(p.Dir) {
			old = x
			break
		}
	}
	existing := old.ID != ""
	if !existing && sync {
		removed, err := removedProject(ctx, n, p.Dir)
		if err != nil || removed {
			return err
		}
	}
	if !existing {
		args := []string{"project", "add"}
		if p.Title != "" {
			args = append(args, "--title", p.Title)
		}
		if _, e := run(ctx, n, "", append(args, p.Dir)...); e != nil {
			return e
		}
		ps, all, e = projects(ctx, n)
		if e != nil {
			return e
		}
		for _, x := range ps {
			if x.Dir == p.Dir {
				old = x
				break
			}
		}
		if old.ID == "" {
			return ErrChanged
		}
	}
	scripts := all[old.ID]
	if existing && sync {
		patch := script{}
		if !p.AutoPull && old.AutoPull {
			patch["autoPull"] = false
		}
		for _, s := range scripts {
			if s["id"] == "lynk-ready" && s["runOnWorktreeCreate"] == true && s["command"] == "lynk project ready" && p.Setup != "" {
				s["command"] = p.Setup
				patch["scripts"] = scripts
			}
		}
		if len(patch) == 0 {
			return nil
		}
		return updateProject(ctx, n, old.ID, patch)
	}
	same := old.Setup == p.Setup && old.AutoPull == p.AutoPull && (p.Title == "" || p.Title == old.Title)
	for _, s := range scripts {
		if s["runOnWorktreeCreate"] == true && s["async"] != false {
			same = false
		}
	}
	if same {
		return nil
	}
	patch := script{"autoPull": p.AutoPull}
	if p.Title != "" && p.Title != old.Title {
		patch["title"] = p.Title
	}
	var setup script
	for _, s := range scripts {
		if s["id"] == "lynk-ready" || s["command"] == p.Setup {
			setup = s
		}
		s["runOnWorktreeCreate"] = false
	}
	if p.Setup != "" {
		if setup == nil {
			setup = script{"id": "lynk-ready", "name": "Prepare checkout", "icon": "configure"}
			scripts = append(scripts, setup)
		}
		setup["runOnWorktreeCreate"] = true
		setup["command"] = p.Setup
		setup["async"] = false
	}
	patch["scripts"] = scripts
	return updateProject(ctx, n, old.ID, patch)
}

func updateProject(ctx context.Context, n *node.Node, id string, patch script) error {
	patch["type"], patch["commandId"], patch["projectId"] = "project.update", rand.Text(), id
	addr, auth, e := access(ctx, n, "orchestration:operate", "settings:write")
	if e != nil {
		return e
	}
	b, _ := json.Marshal(patch)
	req, e := http.NewRequestWithContext(ctx, "POST", "http://"+addr+"/api/projects/mutate", bytes.NewReader(b))
	if e != nil {
		return e
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(req)
	if e != nil {
		return ErrNone
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		why, _ := io.ReadAll(io.LimitReader(res.Body, 300))
		return fmt.Errorf("T3 refused project settings (HTTP %d): %s", res.StatusCode, why)
	}
	return nil
}

// RemoveProject also removes its threads. T3 Code refuses a project that has some without --force.
func RemoveProject(ctx context.Context, n *node.Node, dir string) error {
	_, e := run(ctx, n, "", "project", "remove", "--force", dir)
	return e
}

func AddTools(ctx context.Context, n *node.Node, name string, argv []string) error {
	if len(argv) == 0 || argv[0] == "" || name == "" {
		return errors.New("give the MCP server a name and command")
	}
	conn, e := dial(ctx, n, "settings:write", "providers:manage")
	if e != nil {
		return e
	}
	defer conn.Close()
	server := script{"enabled": true, "transport": script{"type": "stdio", "command": argv[0], "args": argv[1:], "env": []any{}}}
	_, e = ask(conn, "server.updateSettings", script{"patch": script{"mcpServers": script{name: server}}, "sparseResult": true})
	return e
}

// dial opens the connection that T3's own app uses. It ends with the context.
func dial(ctx context.Context, n *node.Node, scopes ...string) (*websocket.Conn, error) {
	addr, auth, e := access(ctx, n, scopes...)
	if e != nil {
		return nil, e
	}
	cfg, e := websocket.NewConfig("ws://"+addr+"/ws?orchestrationProtocol=2&clientCapabilities=settingsSecretReferences", "http://"+addr)
	if e != nil {
		return nil, e
	}
	cfg.Header.Set("Authorization", auth)
	conn, e := cfg.DialContext(ctx)
	if e != nil {
		return nil, ErrNone
	}
	context.AfterFunc(ctx, func() { conn.Close() })
	return conn, nil
}

func ask(conn *websocket.Conn, tag string, payload any) (json.RawMessage, error) {
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	if e := websocket.JSON.Send(conn, script{"_tag": "Request", "id": "1", "tag": tag, "payload": payload, "headers": []any{}}); e != nil {
		return nil, ErrNone
	}
	for {
		var response struct {
			Tag       string `json:"_tag"`
			RequestID string
			Exit      struct {
				Tag   string `json:"_tag"`
				Value json.RawMessage
				Cause []struct {
					Tag   string `json:"_tag"`
					Error struct {
						Tag string `json:"_tag"`
					}
				}
			}
		}
		if websocket.JSON.Receive(conn, &response) != nil {
			return nil, ErrChanged
		}
		if response.Tag == "Exit" && response.RequestID == "1" {
			if response.Exit.Tag != "Success" {
				// Only the names of the errors: their text can repeat the prompt or a key.
				why := ""
				for _, c := range response.Exit.Cause {
					why += " " + c.Tag + " " + c.Error.Tag
				}
				return nil, fmt.Errorf("T3 Code refused %s (%.100s). Check for updates with lynk admin status", tag, strings.TrimSpace(why))
			}
			return response.Exit.Value, nil
		}
	}
}

// ClearSetup removes only the script installed by LYNK.
func ClearSetup(ctx context.Context, n *node.Node) error {
	ps, all, e := projects(ctx, n)
	if errors.Is(e, ErrNone) {
		return nil
	}
	if e != nil {
		return e
	}
	for _, p := range ps {
		old := all[p.ID]
		scripts := withoutSetup(old)
		if len(scripts) != len(old) {
			if e = updateProject(ctx, n, p.ID, script{"scripts": scripts}); e != nil {
				return e
			}
		}
	}
	return nil
}
func withoutSetup(all []script) []script {
	return slices.DeleteFunc(all, func(s script) bool {
		return s["id"] == "lynk-ready" && (s["command"] == "lynk project ready" || s["command"] == `"$HOME/.local/bin/lynk" project ready || [ $? -eq 3 ]`)
	})
}
