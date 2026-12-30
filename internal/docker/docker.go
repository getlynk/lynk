// Package docker uses the Docker CLI and the user's selected engine.
package docker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/node"
)

func Command(ctx context.Context, n *node.Node, args ...string) *exec.Cmd {
	if host := n.Me().Docker; host != "" {
		return CommandOn(ctx, n, host, args...)
	}
	return exec.CommandContext(ctx, "docker", args...)
}

// CommandOn runs Docker with only the requested host override.
func CommandOn(ctx context.Context, n *node.Node, host string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = []string{}
	for _, e := range n.Env() {
		if !strings.HasPrefix(e, "DOCKER_CONTEXT=") && !strings.HasPrefix(e, "DOCKER_HOST=") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	if host != "" {
		cmd.Env = append(cmd.Env, "DOCKER_HOST="+host)
	}
	return cmd
}

func formatOutput(b []byte, err error) (string, error) {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		lines := strings.Split(strings.TrimSpace(string(exit.Stderr)), "\n")
		if tail := strings.Join(lines[max(0, len(lines)-5):], "\n"); tail != "" {
			err = errors.New(tail)
		}
	}
	return strings.TrimSpace(string(b)), err
}

func Output(ctx context.Context, n *node.Node, args ...string) (string, error) {
	b, err := Command(ctx, n, args...).Output()
	return formatOutput(b, err)
}

// OutputOn returns trimmed stdout or the last five lines of a Docker error.
func OutputOn(ctx context.Context, n *node.Node, host string, args ...string) (string, error) {
	b, err := CommandOn(ctx, n, host, args...).Output()
	return formatOutput(b, err)
}

func Ready(ctx context.Context, n *node.Node) error {
	if _, err := exec.LookPath("docker"); err != nil {
		return errors.New("install Docker and its Compose plugin on " + n.Name)
	}
	up := func() bool { return Command(ctx, n, "info", "--format", "{{.ServerVersion}}").Run() == nil }
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if up() {
		return nil
	}
	if n.Me().Docker == "" && wake(ctx, n) {
		for ctx.Err() == nil {
			if up() {
				return nil
			}
			time.Sleep(time.Second)
		}
	}
	return errors.New("start Docker on " + n.Name + " and check docker info")
}

// Engine identifies a local Docker server.
type Engine struct {
	Name string // context name or fallback name
	Host string // local unix:///... socket URL
	ID   string // Docker server ID from docker info
}

// Engines lists distinct local servers without starting Docker. The second
// result reports whether any configured or present local socket failed.
func Engines(ctx context.Context, n *node.Node) ([]Engine, bool) {
	if _, err := exec.LookPath("docker"); err != nil {
		return nil, false
	}
	var candidates []Engine
	paths := map[string]bool{}
	add := func(name, host string, requireExists bool) {
		path, ok := strings.CutPrefix(host, "unix://")
		if !ok || !filepath.IsAbs(path) {
			return
		}
		if requireExists {
			if _, err := os.Stat(path); os.IsNotExist(err) {
				return
			}
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			resolved = filepath.Clean(path)
		}
		if !paths[resolved] {
			paths[resolved] = true
			candidates = append(candidates, Engine{Name: name, Host: host})
		}
	}
	listCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	contexts, err := OutputOn(listCtx, n, "", "context", "ls", "--format", "{{.Name}}\t{{.DockerEndpoint}}")
	cancel()
	if err == nil {
		for line := range strings.Lines(contexts) {
			if name, host, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok {
				add(name, host, true)
			}
		}
	}
	add("configured", n.Me().Docker, false)
	add("environment", os.Getenv("DOCKER_HOST"), false)
	socket := func(name, dir string) {
		if dir == "" {
			return
		}
		path := filepath.Join(dir, "docker.sock")
		if _, err := os.Stat(path); err == nil {
			add(name, "unix://"+path, true)
		}
	}
	socket("default", "/var/run")
	socket("rootless", filepath.Join("/run/user", strconv.Itoa(os.Getuid())))
	socket("rootless", os.Getenv("XDG_RUNTIME_DIR"))
	if home, err := os.UserHomeDir(); err == nil {
		socket("desktop", filepath.Join(home, ".docker/run"))
		socket("orbstack", filepath.Join(home, ".orbstack/run"))
	}

	var engines []Engine
	ids := map[string]bool{}
	unreachable := false
	for _, engine := range candidates {
		infoCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		id, err := OutputOn(infoCtx, n, engine.Host, "info", "--format", "{{.ID}}")
		cancel()
		if err != nil || id == "" {
			unreachable = true
			continue
		}
		if !ids[id] {
			ids[id] = true
			engine.ID = id
			engines = append(engines, engine)
		}
	}
	return engines, unreachable
}
