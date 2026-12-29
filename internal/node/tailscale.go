package node

import (
	"context"
	"os"
	"os/exec"
)

// Tailscale prefers the CLI and also supports the standalone Mac app.
func Tailscale(ctx context.Context, args ...string) *exec.Cmd {
	return tailscaleCommand(ctx, "/Applications/Tailscale.app/Contents/MacOS/Tailscale", args...)
}

func tailscaleCommand(ctx context.Context, app string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "tailscale", args...)
	if cmd.Err != nil {
		if _, err := os.Stat(app); err == nil {
			cmd = exec.CommandContext(ctx, app, args...)
			cmd.Env = append(os.Environ(), "TAILSCALE_BE_CLI=1")
		}
	}
	return cmd
}
