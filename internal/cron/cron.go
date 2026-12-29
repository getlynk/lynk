// Package cron runs commands on a schedule, on any machine of the network.
package cron

import "time"

// Told is the part "crons" of a look: what this machine knows of the crons that run on it. The rest is in the settings.
type Told map[string]State

type State struct {
	Rev     string    `json:"rev,omitempty"` // of the definition it runs by, to see that a change arrived
	Next    time.Time `json:"next,omitzero"`
	Running *Run      `json:"running,omitempty"`
	Last    []Run     `json:"last"`              // newest first, at most 30
	Problem string    `json:"problem,omitempty"` // it can't run: folder or program missing
}

type Run struct {
	ID       string        `json:"id"`
	Start    time.Time     `json:"start"`
	End      time.Time     `json:"end,omitzero"`
	Exit     int           `json:"exit"`
	Duration time.Duration `json:"duration"`
	By       string        `json:"by"`             // schedule, missed, or who pressed run
	Why      string        `json:"why,omitempty"`  // timed out, machine went off
	Tail     string        `json:"tail,omitempty"` // the last lines of a failure
}
