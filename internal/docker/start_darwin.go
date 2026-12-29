package docker

import (
	"context"
	"github.com/getlynk/lynk/internal/node"
	"os/exec"
)

func wake(ctx context.Context, n *node.Node) bool {
	name, _ := Output(ctx, n, "context", "show")
	switch name {
	case "colima":
		return exec.CommandContext(ctx, "colima", "start").Run() == nil
	case "orbstack":
		return exec.CommandContext(ctx, "open", "-ga", "OrbStack").Run() == nil
	}
	return exec.CommandContext(ctx, "open", "-ga", "Docker").Run() == nil || exec.CommandContext(ctx, "open", "-ga", "OrbStack").Run() == nil || exec.CommandContext(ctx, "colima", "start").Run() == nil
}
