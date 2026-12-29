package node

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTailscaleApp(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("TAILSCALE_BE_CLI", "")
	app := filepath.Join(dir, "app")
	if e := os.WriteFile(app, []byte("#!/bin/sh\nprintf '%s %s' \"$TAILSCALE_BE_CLI\" \"$1\""), 0700); e != nil {
		t.Fatal(e)
	}
	for _, want := range []string{"1 status", " status"} {
		if b, e := tailscaleCommand(t.Context(), app, "status").Output(); e != nil || string(b) != want {
			t.Fatal("wrong Tailscale command", e)
		}
		if want == "1 status" {
			if err := os.Link(app, filepath.Join(dir, "tailscale")); err != nil {
				t.Fatal(err)
			}
		}
	}
}
