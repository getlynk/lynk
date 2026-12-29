package cron

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The shell says what is missing, in the output, as it always did for crons.
func TestExecMissingProgram(t *testing.T) {
	dir := t.TempDir()
	r := Exec(t.Context(), Command{Dir: dir, Log: filepath.Join(dir, "output"), Timeout: 5 * time.Second, Line: "no-such-program"})
	if r.Exit != 127 || !strings.Contains(r.Tail, "no-such-program") {
		t.Fatal(r)
	}
}

func TestExecInput(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "output")
	result := Exec(t.Context(), Command{
		Dir: dir, Log: log, Timeout: time.Second,
		Line: `printf '%s\n' "$HOOK_LABEL"; cat; exit 12`,
		Env:  []string{"HOOK_LABEL=ready"}, In: strings.NewReader("data\npassword=example\n"),
	})
	b, err := os.ReadFile(log)
	if err != nil || string(b) != "ready\ndata\n[redacted]\n" || result.Tail != string(b) || result.Exit != 12 {
		t.Fatal("wrong output, redaction or exit code", err, result.Exit)
	}
}
