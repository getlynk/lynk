package runner

import (
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/testnet"
)

// TestGitHub is a network of one machine that does real jobs, to try by hand:
//
//	LYNK_RUNNER_TRY=30m go test -v -timeout 1h -run TestGitHub ./internal/runner
//
// It says how to give it commands. End it with lynk runner rm, so that GitHub forgets the label.
func TestGitHub(t *testing.T) {
	if testing.Short() {
		t.Skip("runs real jobs")
	}
	long, err := time.ParseDuration(os.Getenv("LYNK_RUNNER_TRY"))
	if err != nil {
		t.Skip("set LYNK_RUNNER_TRY=30m to do real jobs")
	}
	w := testnet.New(t, "one")
	hub := w.Start("one", func(d *node.Daemon) {
		Start(d)
		_ = d.Tell("machine", machine.Facts{OS: runtime.GOOS, Arch: runtime.GOARCH, Cores: runtime.NumCPU(), Memory: 16 << 30, MemFree: 12 << 30, DiskFree: 50 << 30, Tools: map[string]machine.Tool{"docker": {OK: runtime.GOOS == "linux"}}})
	})
	fmt.Printf("Try: LYNK_HOME=%s %s runner add try --repo OWNER/NAME\n", hub.Home, testnet.Program(t))
	time.Sleep(long)
}
