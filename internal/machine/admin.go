package machine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"io"

	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

func config(c *cli.Ctx) error {
	p := c.Text("file")
	n := c.Node
	f := n.Settings()
	if c.Has("--rm") {
		if p == "" || p == "network.yaml" || c.Has("--write") {
			return errors.New("name one settings file to remove. LYNK can't work without network.yaml")
		}
		if _, ok := f.Data[p]; !ok {
			return settings.ErrNone
		}
		next, e := n.SaveFrom(c, settings.Change{Base: f.Rev, By: c.By, Why: "Remove " + p, Files: map[string]string{p: ""}})
		if e != nil {
			return e
		}
		c.Set("rev", next.Rev)
		c.Say("Removed %s at %.10s. Bring it back: lynk admin undo %.10s", p, next.Rev, next.Rev)
		return nil
	}
	if !c.Has("--write") {
		if p == "" {
			c.Set("files", f)
			for _, k := range outPaths(f) {
				c.Say("--- %s\n%s", k, f.Data[k])
			}
			return nil
		}
		s, ok := f.Data[p]
		if !ok {
			return settings.ErrNone
		}
		c.Set("file", s)
		_, e := io.WriteString(c.Out, s)
		return e
	}
	if p == "" || !filepath.IsLocal(p) {
		return errors.New("name a settings file to replace")
	}
	b, e := io.ReadAll(io.LimitReader(c.In, 32<<20))
	if e != nil || len(b) >= 32<<20 || len(b) == 0 {
		return errors.New("provide a nonempty file under 32 MB")
	}
	if p == "network.yaml" {
		var network settings.Network
		if settings.Decode(string(b), &network) != nil {
			return errors.New("invalid network settings")
		}
		if network.Hub != f.Network().Hub {
			return errors.New("use lynk admin hub to move the hub")
		}
	}
	if strings.Contains(string(b), n.Key) || n.Vault != "" && strings.Contains(string(b), n.Vault) {
		return errors.New("keep secrets in the vault, outside settings")
	}
	next, e := n.SaveFrom(c, settings.Change{Base: f.Rev, By: c.By, Why: "Replace " + p, Files: map[string]string{p: string(b)}})
	if e != nil {
		return e
	}
	c.Set("rev", next.Rev)
	c.Say("Saved %s at %.10s", p, next.Rev)
	return nil
}
func onHub(c *cli.Ctx, args ...string) error {
	var answer strings.Builder
	out := c.Out
	if c.JSON {
		args = append(args, "--json")
		out = &answer
	}
	code, e := c.Node.Run(c, c.Node.Settings().Network().Hub, node.Call{By: c.By, Argv: args}, nil, out, c.Log)
	if e != nil {
		return e
	}
	if !c.JSON {
		return cli.Exit(code)
	}
	var details map[string]any
	if json.Unmarshal([]byte(answer.String()), &details) != nil {
		return errors.New("could not read the hub response")
	}
	for k, v := range details {
		c.Set(k, v)
	}
	if code != 0 {
		return cli.Exit(code)
	}
	return nil
}
func history(c *cli.Ctx) error {
	p := c.Text("file")
	if p == "" {
		p = "."
	}
	if !c.Node.IsHub() {
		return onHub(c, "admin", "history", p)
	}
	r, e := c.Node.Repo()
	if e != nil {
		return e
	}
	h, e := r.History(c, p)
	if e != nil {
		return e
	}
	c.Set("history", h)
	for _, v := range h {
		c.Say("%.12s %s %s — %s", v.Rev, v.At, v.By, v.Why)
	}
	return nil
}
func undo(c *cli.Ctx) error {
	rev := c.Text("rev")
	if !regexp.MustCompile("^[0-9a-f]{7,64}$").MatchString(rev) {
		return errors.New("give a revision from lynk admin history")
	}
	if !c.Node.IsHub() {
		return onHub(c, "admin", "undo", rev)
	}
	r, e := c.Node.Repo()
	if e != nil {
		return e
	}
	git := func(args ...string) (string, error) {
		b, e := exec.CommandContext(c, "git", append([]string{"-C", r.Dir}, args...)...).Output()
		return string(b), e
	}
	paths, e := git("diff", "--no-renames", "--name-only", "-z", rev+"^", rev, "--")
	if e != nil {
		return errors.New("unknown settings revision")
	}
	files := map[string]string{}
	for _, p := range strings.Split(strings.TrimSuffix(paths, "\x00"), "\x00") {
		if p == "" {
			continue
		}
		text, e := git("show", rev+"^:"+p)
		if e != nil {
			if _, err := git("cat-file", "-e", rev+":"+p); err != nil {
				return e
			}
			text = ""
		}
		if p == "network.yaml" {
			var s settings.Network
			if settings.Decode(text, &s) != nil || s.Hub != c.Node.Name {
				return errors.New("use lynk admin hub to move the hub")
			}
		}
		files[p] = text
	}
	base, e := git("rev-parse", rev)
	if e != nil {
		return e
	}
	next, e := c.Node.SaveFrom(c, settings.Change{Base: strings.TrimSpace(base), By: c.By, Why: "Undo " + rev, Files: files})
	if e != nil {
		return e
	}
	c.Set("rev", next.Rev)
	c.Say("Undid %s at %.10s", rev, next.Rev)
	return nil
}

// Set by main to avoid a dependency cycle with artifact.
var Handover func(context.Context, *node.Node, string) error

func moveHub(c *cli.Ctx) error {
	n := c.Node
	name := c.Text("name")
	if !n.IsHub() {
		return onHub(c, "admin", "hub", name)
	}
	if name == n.Name {
		return errors.New("this machine is already the hub")
	}
	if _, e := n.Find(name); e != nil {
		return e
	}
	if Handover == nil {
		return errors.New("this build cannot transfer the store")
	}
	// After a change or a broken connection it can take a moment until the target has the settings.
	for end := time.Now().Add(30 * time.Second); ; {
		var l node.Look
		if e := n.JSON(c, name, "GET", "/look", nil, &l); e != nil {
			return e
		}
		if l.Machine != name {
			return fmt.Errorf("the address of %s answers as %s. Check it with lynk machine list", name, l.Machine)
		}
		if l.Version != node.Version {
			return fmt.Errorf("%s runs LYNK %s and this machine %s. Run lynk admin update first", name, l.Version, node.Version)
		}
		if l.Rev == n.Settings().Rev {
			break
		}
		if time.Now().After(end) {
			return fmt.Errorf("%s does not get the newest settings. Look at it with lynk machine doctor %s", name, name)
		}
		select {
		case <-c.Done():
			return c.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	if e := Handover(c, n, name); e != nil {
		return e
	}
	c.Say("The hub transfer to %s is committed", name)
	c.Set("hub", name)
	return nil
}
func hubHandlers(d *node.Daemon, restart func()) {
	d.Restart = restart
}
