package simulator

import (
	"os/exec"
	"testing"
)

// The page's own code has no other test: a browser would need a Mac.
func TestPage(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("needs Node")
	}
	if out, err := exec.Command("node", "--test", "testdata/page.test.mjs").CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
}
