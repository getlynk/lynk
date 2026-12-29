package node

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/getlynk/lynk/internal/settings"
)

// Problem is an error that a program can act on: a fixed code, whether waiting helps, and the command that comes next.
type Problem struct {
	Code  string `json:"code"` // fixed words such as machine_away; see docs/design.md
	Text  string `json:"-"`
	Later bool   `json:"later,omitempty"` // the same command can work later
	Next  []Next `json:"next,omitempty"`
	Err   error  `json:"-"`
}

// Next is a command that comes next, and why.
type Next struct {
	Command string `json:"command"`
	Why     string `json:"why,omitempty"`
	Ask     bool   `json:"ask,omitempty"` // it can destroy or take over something: a person has to say yes first
}

func (p *Problem) Error() string { return p.Text }
func (p *Problem) Unwrap() error { return p.Err }
func (p *Problem) Details() map[string]any {
	out := map[string]any{"code": p.Code}
	if p.Later {
		out["later"] = true
	}
	if len(p.Next) > 0 {
		out["next"] = p.Next
	}
	return out
}

// Fix gives a peer a command it can offer to its caller.
func Fix(code, text, command string, ask bool) *Problem {
	return &Problem{Code: code, Text: text, Next: []Next{{Command: command, Ask: ask}}}
}

// Explain is shared by the command line and peer handlers. Keep the original
// error for errors.Is, including when the caller has added context.
func Explain(err error) *Problem {
	var p *Problem
	var conflict *settings.Conflict
	var failed *Failed
	switch {
	case errors.As(err, &p):
		return p
	case errors.Is(err, ErrAway):
		p = Fix("machine_away", err.Error(), "lynk machine list", false)
		p.Later = true
	case errors.Is(err, ErrPaused):
		p = Fix("hub_paused", err.Error(), "lynk admin status", false)
		p.Later = true
	case errors.Is(err, errOff):
		p = Fix("daemon_off", err.Error(), "lynk machine doctor", false)
	case errors.Is(err, ErrNotSetUp):
		p = Fix("not_set_up", err.Error(), "lynk machine setup", false)
	case errors.As(err, &conflict):
		p = Fix("settings_conflict", err.Error(), "lynk admin history", false)
	case errors.As(err, &failed) && failed.Status == http.StatusTooManyRequests:
		p = &Problem{Code: "daily_limit", Text: err.Error(), Later: true}
	default:
		return nil
	}
	p.Err = err
	return p
}

// Reject leaves the plain body intact for older peers. Only the code, retry
// flag and commands cross in the header, never a wrapped error.
func Reject(w http.ResponseWriter, err error, status int) {
	if p := Explain(err); p != nil {
		if b, e := json.Marshal(p); e == nil {
			w.Header().Set("X-Lynk-Problem", string(b))
		}
	}
	http.Error(w, err.Error(), status)
}
