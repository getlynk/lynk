package simulator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/site"
	"github.com/getlynk/lynk/internal/t3"
)

// An agent holds one only while it needs it. Without this, they ask for a day to be safe.
const (
	agentAdds  = 4
	agentKeeps = 24 // for a person who tries it later
)

func Commands() []cli.Command {
	hours := func(agent int) cli.Arg {
		return cli.Count("--hours", fmt.Sprintf("how long you need it from now on, at most 72, or %d for an agent", agent))
	}
	return []cli.Command{
		{Noun: "simulator", Verb: "add", Summary: "get an iOS or Android simulator of your own on the machine with the most room, or wait for one",
			Args: []cli.Arg{cli.Name, cli.Yes("--android", "an Android phone instead of an iPhone"), cli.Option("--device", "DEVICE", `such as "iPhone Duo", iPad or "Pixel Tablet". Without it, the usual phone`),
				cli.Option("--system", "VERSION", "of iOS, such as 27 or 26.5, or of Android, such as 17. Without it, the newest"), hours(agentAdds).Or("2"),
				cli.Option("--on", "MACHINE", "only this machine"), cli.Yes("--mac", "only a Mac, for work that needs Xcode there, such as xcodebuild test"), cli.Yes("--share", "use the one that is there with this name, also when it is for another thread"), cli.Count("--wait", "minutes to wait for room").Or("30")}, Run: add},
		{Noun: "simulator", Verb: "list", Summary: "show who has which simulator until when, and who waits", Run: list},
		{Noun: "simulator", Verb: "keep", Summary: "keep a simulator longer", Args: []cli.Arg{cli.Name, hours(agentKeeps).Must()}, Run: func(c *cli.Ctx) error {
			h, err := mine(c)
			if err != nil {
				return err
			}
			me := thread(c)
			if me.ID != "" && me.ID != h.Thread.ID {
				return node.Fix("simulator_taken", h.Name+" is there for "+cmp.Or(h.Thread.Title, h.By), "lynk simulator list", false)
			}
			n, err := number(c, me, agentKeeps)
			if err != nil {
				return err
			}
			if err := c.Node.JSON(c, h.Machine, "POST", "/simulator/keep", Ask{Name: h.Name, Hours: n}, &h); err != nil {
				return err
			}
			c.Set("simulator", h)
			c.Say("%s stays on %s until %s", h.Name, h.Machine, h.Until.Local().Format("Mon 15:04"))
			return nil
		}},
		{Noun: "simulator", Verb: "rm", Summary: "give a simulator back, or stop waiting for one. What is on it is lost", Args: []cli.Arg{cli.Name, cli.Yes("--force", "also when it is for another thread, or somebody watches it")}, Run: rm},
		{Noun: "simulator", Verb: "open", Summary: "show the address where you use a running simulator in a browser", Args: []cli.Arg{cli.Name}, On: true, Run: func(c *cli.Ctx) error {
			on, name := c.Node.Name, c.Text("name")
			if _, err := local.find(c, name); err == nil {
			} else if looks, _ := c.Node.Looks(c); true {
				h, ok := held(looks, name)
				if !ok {
					return err
				}
				on = h.Machine
			}
			at := address(c.Node, on, name)
			c.Set("address", at)
			c.Say("%s", at)
			return nil
		}},
		{Noun: "simulator", Verb: "pass", Summary: "a pass for one look at a simulator, for the page", Args: []cli.Arg{cli.Name}, On: true, Hidden: true, Run: func(c *cli.Ctx) error {
			var p pass
			if err := c.Node.JSON(c, c.Node.Name, "POST", "/simulator/pass", c.Text("name"), &p); err != nil {
				return err
			}
			c.Set("pass", p)
			c.Say("The page reads this with --json. It is good for 30 seconds.")
			return nil
		}},
	}
}

func address(n *node.Node, on, name string) string {
	return site.PageAddress(n.Settings()) + "/simulator/?" + url.Values{"on": {on}, "name": {name}}.Encode()
}

func number(c *cli.Ctx, by Thread, agent int) (int, error) {
	n := c.Int("--hours")
	if n < 1 || n > 72 {
		return 0, cli.Wrong{Text: "--hours is a number from 1 to 72"}
	}
	if by.ID != "" && n > agent {
		return 0, cli.Wrong{Text: fmt.Sprintf("an agent gets at most %d hours at a time here. Need it longer? Run lynk simulator add %s again before they are over", agent, c.Text("name"))}
	}
	return n, nil
}

func mine(c *cli.Ctx) (Held, error) {
	looks, err := c.Node.Looks(c)
	if err != nil {
		return Held{}, err
	}
	h, ok := held(looks, c.Text("name"))
	if !ok {
		return h, missing(c.Text("name"))
	}
	return h, nil
}

// thread is the one whose agent runs this command, or none.
func thread(c *cli.Ctx) Thread {
	id := os.Getenv("T3CODE_THREAD_ID")
	if id == "" {
		return Thread{}
	}
	t, _ := t3.First(c, c.Node, id) // without T3's list the ID alone has to do
	return Thread{ID: t.ID, Title: t.Title, Link: t.Link, Machine: c.Node.Name}
}

func add(c *cli.Ctx) error {
	name := c.Text("name")
	if err := settings.GoodName(name); err != nil {
		return err
	}
	if on := c.Text("--on"); on != "" {
		if _, err := c.Node.Find(on); err != nil {
			return err
		}
	}
	me := thread(c)
	hours, err := number(c, me, agentAdds)
	if err != nil {
		return err
	}
	a := Ask{Name: name, Device: c.Text("--device"), System: c.Text("--system"), Hours: hours, On: c.Text("--on"), By: c.By, Thread: me, Share: c.Has("--share"), Mac: c.Has("--mac")}
	if c.Has("--android") {
		if a.Mac {
			return cli.Wrong{Text: "Android simulators run on Linux only. Leave out --mac"}
		}
		a.System = strings.TrimSpace(droid + " " + strings.TrimSpace(strings.TrimPrefix(a.System, droid)))
	}
	hub := c.Node.Settings().Network().Hub
	leave := func() {
		ctx, stop := context.WithTimeout(context.WithoutCancel(c), 5*time.Second)
		defer stop()
		_ = c.Node.JSON(ctx, hub, "POST", "/simulator/cancel", a, nil)
	}
	defer func() {
		if c.Err() != nil { // interrupted
			leave()
		}
	}()
	end := time.Now().Add(time.Duration(c.Int("--wait")) * time.Minute)
	said := ""
	for {
		var got answer
		err := c.Node.JSON(c, hub, "POST", "/simulator/ask", a, &got)
		switch {
		case errors.Is(err, node.ErrAway) && time.Now().Before(end):
			got.Why = "the hub does not answer"
			select {
			case <-c.Done():
			case <-time.After(5 * time.Second):
			}
		case err != nil:
			return err
		}
		if h := got.Held; h != nil {
			at := address(c.Node, h.Machine, h.Name)
			c.Set("simulator", h)
			c.Set("address", at)
			c.Say("%s runs on %s until %s", h.Name, h.Machine, h.Until.Local().Format("Mon 15:04"))
			c.Say("%s, %s, ID %s", h.Device, label(h.System), h.ID)
			c.Say("Use it in a browser: %s", at)
			if h.ADB != "" {
				c.Say("Copy an .apk with x86_64 to %s. There, use:", h.Machine)
				c.Say("  %s install APP.apk | shell am start -n PACKAGE/ACTIVITY | shell uiautomator dump | shell input tap X Y | exec-out screencap -p > FILE.png", h.ADB)
			}
			if h.X86Sim {
				c.Say("It runs on Linux with x86Sim, so Xcode and simctl do not know it. Build the .app for the iOS simulator on a Mac and copy it to %s. There, use:", h.Machine)
				c.Say("  x86sim --phone %s install PATH.app | launch BUNDLE_ID | snapshot | tap @e3 | screenshot FILE.png", h.Name)
				if h.Device == "iPhone Duo" {
					c.Say("Unfold it, or use closed, half-portrait or half-landscape instead of open. Then snapshot says which screen is on:")
					c.Say(`  echo '{"steps":[{"sim_fold":{"pose":"open"}}]}' | x86sim --phone %s flow run /dev/stdin`, h.Name)
				}
				c.Say("For work that needs Xcode on the same machine, give it back and add one with --mac")
			}
			if h.Thread.ID == a.Thread.ID {
				c.Next("lynk simulator rm "+h.Name, "give it back right after the last check that needs it, before you report or wait", false)
			}
			return nil
		}
		if !got.Since.IsZero() {
			a.Since = got.Since
		}
		now := "Waiting"
		if got.Start != "" {
			now = "Starting on " + got.Start
		} else if got.Before > 0 {
			now += fmt.Sprintf(", %d before you", got.Before)
		}
		if got.Start == "" && got.Why != "" {
			now += ". " + got.Why
		}
		if now != said {
			c.Note("%s", now)
			said = now
		}
		if c.Err() != nil {
			return c.Err()
		}
		if got.Start == "" && time.Now().After(end) {
			leave()
			return &node.Problem{Code: "simulator_waiting", Later: true, Text: "no machine has room yet. " + got.Why,
				Next: []node.Next{{Command: "lynk simulator list", Why: "see who has one"}}}
		}
	}
}

// owner finds for whom a simulator is, or somebody who waits for one.
func owner(c *cli.Ctx, name string) (t Thread, by string, ok bool) {
	looks, _ := c.Node.Looks(c)
	if h, ok := held(looks, name); ok {
		return h.Thread, h.By, true
	}
	for _, l := range looks {
		t, _ := told(l)
		for _, w := range t.Waiting {
			if w.Name == name {
				return w.Thread, w.By, true
			}
		}
	}
	return Thread{}, "", false
}

func rm(c *cli.Ctx) error {
	me := thread(c)
	agent := me.ID != "" && !c.Has("--force")
	if t, by, ok := owner(c, c.Text("name")); ok && agent && t.ID != me.ID {
		return taken(c.Text("name"), t, by)
	}
	var withdrawn bool
	if err := c.Node.JSON(c, c.Node.Settings().Network().Hub, "POST", "/simulator/cancel", Ask{Name: c.Text("name"), Thread: me, Share: agent}, &withdrawn); err == nil && withdrawn {
		c.Say("%s does not wait any more", c.Text("name"))
		return nil
	}
	h, err := mine(c)
	if err != nil {
		return err
	}
	if err := c.Node.JSON(c, h.Machine, "POST", "/simulator/drop", leave{Name: h.ID, By: c.By, Thread: me, Force: c.Has("--force")}, nil); err != nil {
		return err
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && c.Err() == nil; time.Sleep(50 * time.Millisecond) {
		if _, err := mine(c); err != nil { // the hub knows it too
			break
		}
	}
	c.Say("removed %s from %s", h.Name, h.Machine)
	return nil
}

func list(c *cli.Ctx) error {
	looks, err := c.Node.Looks(c)
	if err != nil {
		return err
	}
	all, waiting, systems, androids := []Held{}, []Waiting{}, map[string]map[string][]string{}, map[string]map[string][]string{}
	for name, l := range looks {
		t, ok := told(l)
		all, waiting = append(all, t.Held...), append(waiting, t.Waiting...)
		if len(t.Systems) > 0 {
			systems[name] = t.Systems
		}
		if len(t.Android) > 0 {
			androids[name] = t.Android
		}
		if !ok && len(t.Systems)+len(t.Android) > 0 {
			c.Note("%s is away", name)
		}
	}
	slices.SortFunc(all, func(a, b Held) int { return a.Until.Compare(b.Until) })
	c.Set("simulators", all)
	c.Set("waiting", waiting)
	c.Set("systems", systems)
	c.Set("android", androids)
	rows := [][]string{{"NAME", "MACHINE", "DEVICE", "UNTIL", "FOR"}}
	for _, h := range all {
		rows = append(rows, []string{h.Name, h.Machine, h.Device + ", " + label(h.System), h.Until.Local().Format("Mon 15:04"), cmp.Or(h.Thread.Title, h.By)})
	}
	for _, w := range waiting {
		state := "waiting"
		if w.Machine != "" {
			state = "starting"
		}
		what := w.Device
		if w.System != "" {
			what = strings.TrimPrefix(what+", "+label(w.System), ", ")
		}
		rows = append(rows, []string{w.Name, w.Machine, what, state, cmp.Or(w.Thread.Title, w.By)})
	}
	if len(rows) > 1 {
		c.Table(rows)
	} else {
		c.Say("Nobody has a simulator from LYNK. Get one: lynk simulator add NAME")
	}
	var machines []string
	for name := range looks {
		var v []string
		for _, some := range []map[string][]string{systems[name], androids[name]} {
			for i, x := range slices.SortedFunc(maps.Keys(some), versionOrder) {
				if i == 0 {
					x = label(x)
				}
				v = append(v, strings.TrimPrefix(x, strings.Repeat(droid+" ", min(i, 1))))
			}
		}
		if len(v) > 0 {
			machines = append(machines, name+" has "+strings.Join(v, " and "))
		}
	}
	slices.Sort(machines)
	for _, m := range machines {
		c.Say("%s", m)
	}
	return nil
}
