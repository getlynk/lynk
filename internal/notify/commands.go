package notify

import (
	"errors"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

func Commands() []cli.Command {
	return []cli.Command{
		{Noun: "phone", Verb: "send", Summary: "send a message on every channel", Args: []cli.Arg{cli.Word("title", "TITLE", ""), cli.Option("--text", "TEXT", "message, or - for stdin"), cli.Option("--link", "URL", "open this link"), cli.Yes("--again", "send even if this title went out in the last hour")}, Run: func(c *cli.Ctx) error {
			text := c.Text("--text")
			if text == "-" {
				b, err := io.ReadAll(c.In)
				if err != nil {
					return err
				}
				text = string(b)
			}
			sent, err := enqueue(c, c.Node, Message{Title: c.Text("title"), Text: text, Link: c.Text("--link"), Again: c.Has("--again")}, nil)
			c.Set("sent", sent)
			if err == nil {
				if sent {
					c.Say("Sent.")
				} else {
					c.Say("Already sent or queued. Use --again to repeat it.")
				}
			}
			return err
		}},
		{Noun: "phone", Verb: "list", Summary: "show recent messages and what is waiting here", Run: func(c *cli.Ctx) error {
			return transact(c.Node, func(h *history, _ func() error) error {
				for i := range h.Entries {
					e := &h.Entries[i]
					e.Trouble = nil
					state := strings.Join(e.Channels, ", ")
					if len(e.Pending) > 0 {
						state += " waiting for " + strings.Join(e.Pending, ", ")
					}
					if e.Sent.IsZero() {
						state = "waiting"
					}
					c.Say("%s  %s  %s", e.At.Format(time.DateTime), state, e.Title)
				}
				c.Set("messages", h.Entries)
				return nil
			})
		}},
		{Noun: "admin", Verb: "notify", Summary: "show, set or test notification channels and agents", Args: []cli.Arg{
			cli.Option("--t3", "", "send a T3 thread").Among("on", "off"),
			cli.Option("--ntfy", "URL", "topic URL or off"), cli.Option("--webhook", "URL", "post JSON here or off"),
			cli.Option("--agent", "PROVIDER/MODEL", "look into failures, default or none"), cli.Option("--repair", "PROVIDER/MODEL", "agent for repairs"), cli.Option("--notice", "PROVIDER/MODEL", "agent for short messages"),
			cli.Yes("--test", "send a test message")}, Run: admin},
	}
}

func admin(c *cli.Ctx) error {
	cfg := c.Node.Settings().Network()
	if c.Has("--t3") || c.Has("--ntfy") || c.Has("--webhook") || c.Has("--agent") || c.Has("--repair") || c.Has("--notice") {
		files, err := c.Node.Save(c, c.By, "Set notifications", func(f settings.Files) (map[string]string, error) {
			cfg = f.Network()
			if c.Has("--t3") {
				on := c.Text("--t3") == "on"
				cfg.Notify.T3 = &on
			}
			for opt, p := range map[string]*string{"--ntfy": &cfg.Notify.Ntfy, "--webhook": &cfg.Notify.Webhook} {
				if !c.Has(opt) {
					continue
				}
				value := c.Text(opt)
				if value == "off" {
					*p = ""
					continue
				}
				u, err := url.Parse(value)
				if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || Redact(value) != value {
					return nil, errors.New("use an HTTP or HTTPS address without credentials")
				}
				*p = value
			}
			for opt, p := range map[string]*string{"--agent": &cfg.Agents.Diagnose, "--repair": &cfg.Agents.Repair, "--notice": &cfg.Agents.Notice} {
				if !c.Has(opt) {
					continue
				}
				value := c.Text(opt)
				if opt == "--agent" {
					cfg.Agents.Off = value == "none"
					if value == "default" {
						*p = ""
						continue
					}
					if cfg.Agents.Off {
						continue
					}
				}
				provider, model, ok := strings.Cut(value, "/")
				if !ok || provider == "" || model == "" {
					return nil, errors.New("give the agent as PROVIDER/MODEL")
				}
				*p = value
			}
			return map[string]string{"network.yaml": settings.Encode(cfg)}, nil
		})
		if err != nil {
			return err
		}
		cfg = files.Network()
		if c.Has("--test") {
			deadline := time.After(6 * time.Second)
			for {
				fresh, err := node.OpenAt(c.Node.Home)
				if err != nil {
					return err
				}
				if settings.Encode(fresh.Settings().Network()) == settings.Encode(cfg) {
					c.Node = fresh
					break
				}
				select {
				case <-deadline:
					return errors.New("saved the channels, but the local copy has not arrived. Repeat --test")
				case <-c.Done():
					return c.Err()
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
	}
	on := cfg.Notify.T3 == nil || *cfg.Notify.T3
	c.Set("channels", map[string]bool{"t3": on, "ntfy": cfg.Notify.Ntfy != "", "webhook": cfg.Notify.Webhook != ""})
	c.Set("agents", cfg.Agents)
	c.Say("T3 %t   ntfy %t   webhook %t", on, cfg.Notify.Ntfy != "", cfg.Notify.Webhook != "")
	agent := cfg.Agents.Diagnose
	if agent == "" {
		agent = "project default"
	}
	if cfg.Agents.Off {
		agent = "none"
	}
	c.Say("Failure agent: %s", agent)
	if c.Has("--test") {
		return Send(c, c.Node, Message{Title: "LYNK test from " + c.Node.Name, Again: true})
	}
	return nil
}
