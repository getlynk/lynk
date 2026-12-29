package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Check the literals where modules construct a Problem, a status fix or a
// parser error, including the ones sent by the daemon on another machine.
func TestKnownCodes(t *testing.T) {
	code := regexp.MustCompile(`\b(?:Code:\s*|(?:Fix|usage|r\.add)\(\s*|Set\("code",\s*)"([a-z0-9_]+)"`)
	if err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range code.FindAllSubmatch(b, -1) {
			if Codes[string(m[1])] == "" {
				t.Errorf("%s: add %q to cli.Codes", path, m[1])
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
