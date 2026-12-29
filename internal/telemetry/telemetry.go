// Package telemetry counts how LYNK is used, unless switched off. Never names, paths, addresses, commands or content.
// docs/telemetry.md lists every event.
package telemetry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"time"
)

// Key is the PostHog project key, set when a release is built. Without it nothing is ever sent.
var Key, Host = "", "https://us.i.posthog.com"

var idPattern = regexp.MustCompile("^[0-9a-f]{32}$")

func enabled(n *node.Node) bool {
	s := n.Settings().Network()
	return Key != "" && node.Version != "" && node.Version != "dev" && os.Getenv("DO_NOT_TRACK") == "" && os.Getenv("CI") == "" && (s.Telemetry == nil || *s.Telemetry) && idPattern.MatchString(s.TelemetryID)
}

// Count drops arbitrary dimensions and unknown events. Never wait for another writer or the network.
func Count(n *node.Node, event string, _ map[string]any) {
	switch event {
	case "start", "setup", "join", "update", "clean", "project", "site", "cron", "runner", "artifact":
	default:
		return
	}
	if !enabled(n) {
		return
	}
	p := n.State("counts", event)
	if os.MkdirAll(filepath.Dir(p), 0700) != nil {
		return
	}
	f, e := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write([]byte{1})
}
func payload(n *node.Node) map[string]any {
	if !enabled(n) {
		return nil
	}
	counts := map[string]int64{}
	for _, k := range []string{"start", "setup", "join", "update", "clean", "project", "site", "cron", "runner", "artifact"} {
		if s, e := os.Stat(n.State("counts", k)); e == nil && s.Mode().IsRegular() && s.Size() > 0 {
			counts[k] = s.Size()
		}
	}
	return map[string]any{"event": "lynk_daily", "properties": map[string]any{"distinct_id": n.Settings().Network().TelemetryID, "$process_person_profile": false, "$geoip_disable": true, "$ip": nil, "version": node.Version, "os": runtime.GOOS, "machines": len(n.Settings().Machines()), "counts": counts}}
}
func send(ctx context.Context, n *node.Node) error {
	if !enabled(n) {
		return os.RemoveAll(n.State("counts"))
	}
	if s, e := os.Stat(n.State("sent")); e == nil && time.Since(s.ModTime()) < 24*time.Hour {
		return nil
	}
	data := payload(n)
	if data == nil {
		return nil
	}
	data["api_key"] = Key
	b, _ := json.Marshal(data)
	req, e := http.NewRequestWithContext(ctx, "POST", Host+"/capture/", bytes.NewReader(b))
	if e != nil {
		return errors.New("invalid telemetry address")
	}
	req.Header.Set("Content-Type", "application/json")
	res, e := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if e != nil {
		return errors.New("could not send counts")
	}
	res.Body.Close()
	if res.StatusCode/100 != 2 {
		return errors.New("counts were refused")
	}
	for k, size := range data["properties"].(map[string]any)["counts"].(map[string]int64) {
		p := n.State("counts", k)
		if st, e := os.Stat(p); e == nil {
			_ = os.Truncate(p, max(0, st.Size()-size))
		}
	}
	return node.WriteFile(n.State("sent"), nil)
}
func Commands() []cli.Command {
	return []cli.Command{{Noun: "admin", Verb: "telemetry", Summary: "see or switch anonymous daily counts", Args: []cli.Arg{cli.Word("mode", "", "").Among("on", "off", "show").Maybe()}, Run: func(c *cli.Ctx) error {
		mode := c.Text("mode")
		n := c.Node
		if mode == "on" || mode == "off" {
			on := mode == "on"
			f, e := n.Save(c, c.By, "Telemetry "+mode, func(f settings.Files) (map[string]string, error) {
				s := f.Network()
				s.Telemetry = &on
				if on && !idPattern.MatchString(s.TelemetryID) {
					s.TelemetryID = NewID()
				}
				return map[string]string{"network.yaml": settings.Encode(s)}, nil
			})
			if e != nil {
				return e
			}
			c.Set("enabled", *f.Network().Telemetry)
			c.Say("Telemetry %s", mode)
			if !on {
				return os.RemoveAll(n.State("counts"))
			}
			return nil
		}
		p := payload(n)
		c.Set("payload", p)
		if p == nil {
			c.Say("Nothing will be sent.")
			return nil
		}
		return json.NewEncoder(c.Out).Encode(p)
	}}}
}
func NewID() string { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func Start(d *node.Daemon) {
	Count(d.Node, "start", nil)
	d.OnChange(func(old, next settings.Files) {
		if !enabled(d.Node) {
			_ = os.RemoveAll(d.State("counts"))
			return
		}
		if !d.IsHub() || old.Rev == "" {
			return
		}
		for _, k := range []string{"project", "site", "cron", "runner"} {
			for _, name := range next.Names(k + "s") {
				p := k + "s/" + name + ".yaml"
				if old.Data[p] == "" {
					Count(d.Node, k, nil)
				}
			}
		}
	})
	d.Every("daily counts", time.Hour, func(ctx context.Context) error { return send(ctx, d.Node) })
}
