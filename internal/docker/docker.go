// Package docker uses the Docker CLI and the user's selected engine.
package docker

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/node"
)

func Command(ctx context.Context, n *node.Node, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "docker", args...)
	if host := n.Me().Docker; host != "" {
		for _, e := range n.Env() {
			if !strings.HasPrefix(e, "DOCKER_CONTEXT=") {
				cmd.Env = append(cmd.Env, e)
			}
		}
		cmd.Env = append(cmd.Env, "DOCKER_HOST="+host)
	}
	return cmd
}

func Output(ctx context.Context, n *node.Node, args ...string) (string, error) {
	b, err := Command(ctx, n, args...).Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		lines := strings.Split(strings.TrimSpace(string(exit.Stderr)), "\n")
		if tail := strings.Join(lines[max(0, len(lines)-5):], "\n"); tail != "" {
			err = errors.New(tail)
		}
	}
	return strings.TrimSpace(string(b)), err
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
