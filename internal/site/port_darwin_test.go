package site

import "testing"

func TestClassifyDarwin(t *testing.T) {
	t.Parallel()
	labels := map[int]string{100: "lynk-site-demo"}
	// Child listener (pid 102) spawned by pnpm (101) under launchd service sh (100).
	got := classifyDarwin(labels, []darwinProc{{102, "node"}, {101, "pnpm"}, {100, "sh"}})
	if got.Unit != "lynk-site-demo" || got.Session || got.Ephemeral {
		t.Fatalf("descendant of launchd unit misclassified: %+v", got)
	}
	// Listener inside an agent tree without a launchd label.
	got = classifyDarwin(labels, []darwinProc{{202, "node"}, {201, "sh"}, {200, "claude"}})
	if !got.Ephemeral || !got.Session || got.Unit != "claude" {
		t.Fatalf("agent descendant misclassified: %+v", got)
	}
	// Ordinary terminal session process.
	got = classifyDarwin(labels, []darwinProc{{302, "node"}, {301, "zsh"}})
	if got.Ephemeral || !got.Session {
		t.Fatalf("terminal process misclassified: %+v", got)
	}
}
