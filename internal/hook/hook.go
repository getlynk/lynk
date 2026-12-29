// Package hook runs a command when something arrives: from the internet, from a device of the tailnet, or from LYNK itself.
//
// The gateway process checks who calls and passes the delivery to the machine of the hook (receive.go, verify.go, funnel.go).
// The daemon there keeps it before the sender hears yes, and one command after the other works through what waits
// (store.go, run.go).
package hook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/settings"
)

// PrivatePort shows the hooks of a machine to the tailnet. FunnelPort is only on loopback, for Tailscale Funnel.
const PrivatePort, FunnelPort = 8446, 8944

// Ways in, which the listener decides and never the request.
const (
	Private = ""
	Domain  = "domain"
	Funnel  = "funnel"
)

// Delivery is one thing that arrived.
type Delivery struct {
	Hook   string            `json:"hook"` // settings.Hook.ID
	ID     string            `json:"id"`   // of the sender, or made here. The same one again is not run again
	Via    string            `json:"via"`  // a way in, or "run" by hand, or "work"
	At     time.Time         `json:"at"`
	Header map[string]string `json:"header,omitempty"` // names in lower case, only what the command may see
	Body   []byte            `json:"body"`
	Again  string            `json:"again,omitempty"` // the delivery that this one repeats by hand
}

// Told is the part "hooks" of a look: by name, the hooks that run on this machine.
type Told map[string]State

type State struct {
	Hook    string `json:"hook"` // guards against an old look after a name is reused
	Waiting int    `json:"waiting"`
	Problem string `json:"problem,omitempty"`
	Running *Run   `json:"running,omitempty"`
	Last    []Run  `json:"last"` // newest first, at most 30
}

type Run struct {
	ID       string        `json:"id"`       // made by LYNK
	Delivery string        `json:"delivery"` // of the sender: text from outside
	Via      string        `json:"via"`
	Arrived  time.Time     `json:"arrived"`
	Start    time.Time     `json:"start"`
	End      time.Time     `json:"end,omitzero"`
	Exit     int           `json:"exit"`
	Why      string        `json:"why,omitempty"`
	Duration time.Duration `json:"duration"`
	Try      int           `json:"try"`
}

// Received is the part "received" of a look: by the ID of a hook, what the ways in of this machine turned away or left out.
type Received map[string]Turned

type Turned struct {
	Refused, Left         int       // since the gateway started
	LastRefused, LastPing time.Time `json:",omitzero"`
	LastLeft              time.Time `json:",omitzero"`
	WhyRefused, WhyLeft   string    // in LYNK's words, nothing from the sender
}

// ErrLater: stopped, moving, away or no room. The sender should try again.
var ErrLater = errors.New("the hook takes nothing now")

// Host is where public hooks are if the network has a domain.
func Host(f settings.Files) string {
	if d := f.Network().Domain; d != "" {
		return "hooks." + d
	}
	return ""
}

// Address is what a sender calls. Without the secret, the part of --verify url that nobody may see again is left out.
func Address(f settings.Files, h settings.Hook, secret string) string {
	host := ""
	switch h.Via {
	case Domain:
		host = Host(f)
	case Funnel:
		if n := f.Network().Funnel; n != nil {
			m, _ := f.Machine(n.On)
			if host = strings.TrimSuffix(m.Host, "."); n.Port != 443 {
				host += fmt.Sprintf(":%d", n.Port)
			}
		}
	default:
		m, _ := f.Machine(h.On)
		host = fmt.Sprintf("%s:%d", strings.TrimSuffix(m.Host, "."), PrivatePort)
	}
	at := "https://" + host + "/" + h.Name
	if h.Verify == "url" {
		if secret == "" {
			secret = "[secret]"
		}
		at += "/" + secret
	}
	return at
}

// Token lets the gateway deliver and do nothing else: it is not the network key.
func Token(key string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("lynk/hook/deliver/v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

// Secret is sealed in the vault under hook/ID.
type Secret struct {
	Current string `json:"current"`
	Old     []Old  `json:"old,omitempty"`
}

// Old is an earlier secret that still counts for a while.
type Old struct {
	Key   string    `json:"key"`
	Until time.Time `json:"until"`
}
