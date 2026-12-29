// Package t3 is the only place that knows T3 Code: its command, its agent tools and its database. Everything read from the
// database is checked first against the columns we need; if T3 changed them, callers get ErrChanged and do nothing risky.
package t3

import (
	"errors"
	"time"

	"github.com/getlynk/lynk/internal/node"
)

var (
	ErrNone    = errors.New("T3 Code is not installed or not running here")
	ErrChanged = node.Fix("update_needed", "T3 Code changed how it keeps this. Update LYNK", "lynk admin update", true)
)

type Status struct {
	Installed   bool              `json:"installed"`
	Running     bool              `json:"running"`
	Version     string            `json:"version,omitempty"`
	Program     string            `json:"program,omitempty"`     // full path; it is often not on PATH
	Environment string            `json:"environment,omitempty"` // id
	Agents      map[string]string `json:"agents,omitempty"`      // provider: ready, or what is missing
}

type Project struct {
	ID, Title, Dir string
	Setup          string // command for new worktrees
	AutoPull       bool
}

// Thread that LYNK starts: to tell a person something, or to have an agent look into a failure.
type Thread struct {
	Schema   string // JSON Schema file for a submitted result
	Dir      string // of a project; empty: LYNK's own folder
	Title    string
	Prompt   string
	Model    string // PROVIDER/MODEL; empty: the project's default
	Worktree bool
	Base     string // optional exact starting commit for a new worktree
	Notice   bool   // only a message to the person: the shortest answer, and it settles by itself
}

type Running struct {
	RunID string    `json:"-"`
	ID    string    `json:"id"`
	Title string    `json:"title"`
	Dir   string    `json:"dir,omitempty"`
	Since time.Time `json:"since"`
	Link  string    `json:"link,omitempty"`
}
