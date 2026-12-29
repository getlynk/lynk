package machine

import (
	"os"
	"testing"

	"github.com/getlynk/lynk/internal/testnet"
)

// An update starts the new program and changes no settings. Its skills have to arrive all the same.
func TestStartBringsSkills(t *testing.T) {
	testnet.Program(t) // built with the real home folder
	w := testnet.New(t, "one")
	n := w.Node["one"]
	t.Setenv("HOME", n.Home)
	w.Start("one", Start)
	w.Wait("the skills of this version", func() bool {
		_, err := os.Stat(n.Data("product/skills/lynk-hooks/SKILL.md"))
		return err == nil
	})
}
