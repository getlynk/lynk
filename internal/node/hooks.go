package node

import (
	"encoding/json"
	"os"
)

// HookProblems reads the last report of the gateway on this machine.
func HookProblems(n *Node) map[string]string {
	var problems map[string]string
	b, _ := os.ReadFile(n.State("hook-problems.json"))
	_ = json.Unmarshal(b, &problems)
	return problems
}
