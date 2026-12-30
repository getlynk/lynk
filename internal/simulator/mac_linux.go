package simulator

import (
	"context"

	"github.com/getlynk/lynk/internal/node"
)

var local = mac{find: func(context.Context, string) (device, error) {
	return device{}, node.Fix("server_missing", "iOS simulators run on a Mac. Choose one with --on", "lynk server list", false)
}, exists: func(context.Context) (map[string]bool, error) { return nil, nil }}
