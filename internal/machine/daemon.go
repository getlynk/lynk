package machine

import (
	"context"
	"crypto/tls"
	"errors"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/service"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/t3"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

var certificateWait = 5 * time.Second

func diagnosis(ctx context.Context, n *node.Node, fix bool) checklist {
	l := inspect(ctx, n, tailscale(ctx), fix)
	l.add("disk", roomy(n.Home), "check lynk machine clean --dry-run", false)
	for _, at := range otherDisks(n.Home) {
		l.add("disk "+at, roomy(at), at+" is nearly full", false)
	}
	if tmp := os.TempDir(); !sameDisk(tmp, n.Home) { // often in memory, and small then
		l.add("temporary folder", roomy(tmp), tmp+" is nearly full. Look for what stopped programs left there", false)
	}
	if n.IsHub() {
		me := n.Me() // by address: a server may not use Tailscale's names itself
		dial := tls.Dialer{NetDialer: &net.Dialer{Timeout: certificateWait}, Config: &tls.Config{ServerName: strings.TrimSuffix(me.Host, ".")}}
		conn, e := dial.DialContext(ctx, "tcp", net.JoinHostPort(me.Address, "8445"))
		ok := false
		if e == nil {
			certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
			ok = len(certs) > 0 && time.Until(certs[0].NotAfter) > 24*time.Hour
			conn.Close()
		}
		l.add("page certificate", ok, "check Tailscale HTTPS and lynk-gateway", false)
	}
	problems := node.HookProblems(n)
	for _, at := range slices.Sorted(maps.Keys(problems)) {
		l.add("hook gateway "+at, false, problems[at], false)
	}
	return append(l, peerChecks(ctx, n, fix)...)
}
func peerChecks(ctx context.Context, n *node.Node, fix bool) checklist {
	var l checklist
	linked, _ := t3.Linked(ctx, n)
	var state delays
	readJSON(n.State("delays.json"), &state)
	for _, m := range n.Settings().Machines() {
		if m.Name == n.Name {
			continue
		}
		var look node.Look
		short, cancel := context.WithTimeout(ctx, 6*time.Second)
		e := n.JSON(short, m.Name, "GET", "/look", nil, &look)
		cancel()
		if e != nil || look.Machine != m.Name {
			if m.AlwaysOn && state.due("away/"+m.Name, time.Now(), 5*time.Minute) {
				l.add("reach "+m.Name, false, "check Tailscale and the LYNK service there", false)
			}
			continue
		}
		l.add("reach "+m.Name, true, "", false)
		ok := linked[m.Name]
		if fix && !ok {
			ok = t3.Link(ctx, n, m.Name) == nil
		}
		l.add("T3 link to "+m.Name, ok, "run lynk machine doctor --fix when both T3s are up", true)
		l.add("clock with "+m.Name, time.Since(look.At).Abs() < time.Minute, "turn on automatic time on both machines", false)
		l.add("version with "+m.Name, look.Version == node.Version, "run lynk admin update --all", false)
		l.add("settings with "+m.Name, look.Rev == n.Settings().Rev, "check the connection to the hub", false)
	}
	return l
}
func doctor(c *cli.Ctx) error {
	n := c.Node
	result := map[string]checklist{}
	if n.Name == "" {
		l := inspect(c, n, tailscale(c), false)
		l.add("network identity", false, "run lynk machine setup or join a hub", false)
		l.show(c)
		return nil
	}
	if _, e := n.Settings().Machine(n.Name); e != nil {
		hub, _ := n.Settings().Machine(n.Settings().Network().Hub)
		var l checklist
		l.add("place in the network", false, n.Name+" was removed. lynk machine join "+hub.Host+" brings it back, lynk admin uninstall takes LYNK off", false)
		l.show(c)
		return nil
	}
	if c.Has("name") {
		if _, e := n.Find(c.Text("name")); e != nil {
			return e
		}
	}
	for _, m := range n.Settings().Machines() {
		if c.Has("name") && m.Name != c.Text("name") {
			continue
		}
		var l checklist
		if m.Name == n.Name {
			l = diagnosis(c, n, c.Has("--fix"))
		} else {
			path := "/machine/doctor"
			if c.Has("--fix") {
				path += "?fix"
			}
			if e := n.JSON(c, m.Name, "POST", path, nil, &l); e != nil {
				if m.AlwaysOn {
					l.add("reach "+m.Name, false, "check Tailscale and the LYNK service there", false)
				} else {
					c.Say("%s is away.", m.Name)
				}
			}
		}
		c.Say("%s", m.Name)
		l.show(c)
		result[m.Name] = l
	}
	c.Set("machines", result)
	return nil
}
func Start(d *node.Daemon) {
	hubHandlers(d, func() {
		time.AfterFunc(time.Second, func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			_ = service.Restart(ctx, "lynk-gateway")
			_ = service.Restart(ctx, "lynk")
		})
	})
	updateHandlers(d)
	if h, _ := os.UserHomeDir(); h == d.Home {
		d.Every("device details", time.Minute, func(ctx context.Context) error {
			v, _ := t3.Look(ctx, d.Node)
			return reconcile(ctx, d.Node, tailscale(ctx), v.Environment)
		})
		path := node.Program()
		started, _ := os.Stat(path)
		d.Every("program", time.Minute, func(ctx context.Context) error {
			if !replaced(path, started) {
				return nil
			}
			end, e := SiteOperation(d.Node, true)
			if e != nil {
				return e // a site is being copied. The next look is in a minute
			}
			defer end()
			return errors.Join(service.Restart(ctx, "lynk-gateway"), service.Restart(ctx, "lynk"))
		})
	}
	d.Mux.HandleFunc("POST /machine/doctor", func(w http.ResponseWriter, r *http.Request) {
		node.Reply(w, diagnosis(r.Context(), d.Node, r.URL.Query().Has("fix")))
	})
	agentChanges := make(chan struct{}, 1)
	d.Go(func(ctx context.Context) {
		// An update brings new skills with it.
		if home, _ := os.UserHomeDir(); home == d.Home && d.Name != "" && agents(ctx, d.Node, true, false) != nil {
			select {
			case agentChanges <- struct{}{}:
			default:
			}
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-agentChanges:
				if e := agents(ctx, d.Node, false, false); e != nil {
					d.Log.Warn("check agent files with lynk admin agents --check")
				}
			}
		}
	})
	d.OnChange(func(old, f settings.Files) {
		if old.Rev != "" {
			before, _ := old.Machine(d.Name)
			after, e := f.Machine(d.Name)
			if h, _ := os.UserHomeDir(); e == nil && h == d.Home && before.Address != after.Address {
				time.AfterFunc(time.Second, func() { _ = service.Restart(context.Background(), "lynk") })
			}
		}
		if home, _ := os.UserHomeDir(); home == d.Home && old.Rev != "" && agentChange(old, f) {
			select {
			case agentChanges <- struct{}{}:
			default:
			}
		}
		hub, e := f.Machine(f.Network().Hub)
		if e == nil && endpoint(hub.Address) != d.Hub {
			id := d.Identity
			id.Hub = endpoint(hub.Address)
			_ = node.WriteJSON(d.Config("node.json"), id)
		}
	})
	var s sampler
	var steps atomic.Pointer[checklist]
	var networkProblems atomic.Pointer[[]Problem]
	if d.IsHub() {
		monitorPeers(d, &networkProblems)
	} else {
		watchHub(d)
	}
	d.Every("machine", 10*time.Second, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		f := s.sample(ctx, d.Node)
		if problem := d.MoveProblem(); problem != "" {
			f.Problems = append(f.Problems, Problem{"hub move", problem, false})
		}
		if _, err := os.Stat(d.Data("writes-paused")); d.IsHub() && err == nil {
			f.Problems = append(f.Problems, Problem{"hub paused", "writes are paused", false})
		}
		if p := steps.Load(); p != nil {
			f.Steps = *p
			for _, v := range *p {
				if !v.Done && v.Name != "hub move" && !strings.HasPrefix(v.Name, "reach ") {
					f.Problems = append(f.Problems, Problem{v.Name, v.Do, v.Fix})
				}
			}
		}
		if p := networkProblems.Load(); p != nil {
			f.Problems = append(f.Problems, (*p)...)
		}
		for k, v := range f.Checks {
			key := "backup/" + d.Name + "/" + k
			if v.OK {
				_ = notify.Solved(ctx, d.Node, key)
			} else {
				_ = notify.Report(ctx, d.Node, notify.Trouble{Key: key, Title: "Backup " + k + " is overdue on " + d.Name, Log: "Check the latest successful backup mark.", Do: "tell"})
			}
			if !v.OK {
				f.Problems = append(f.Problems, Problem{"backup " + k, "check the last successful backup", false})
			}
		}
		if err := d.Tell("machine", f); err != nil {
			return err
		}
		return nil
	})
	d.Every("watched services", time.Minute, func(ctx context.Context) error { return watchGroups(ctx, d) })
	d.Go(func(ctx context.Context) { watchSteps(ctx, d, &steps) })
	d.Go(func(ctx context.Context) {
		for {
			now := time.Now()
			next := time.Date(now.Year(), now.Month(), now.Day(), 3, 0, 0, 0, time.Local)
			if !next.After(now) {
				next = next.AddDate(0, 0, 1)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Until(next)):
			}
			if home, _ := os.UserHomeDir(); home != d.Home {
				continue
			}
			if e := cleanup(ctx, d.Node, false, func(string, ...any) {}); e != nil {
				_ = notify.Report(ctx, d.Node, notify.Trouble{Key: "clean/" + d.Name, Title: "Cleanup needs attention on " + d.Name, Log: e.Error(), Do: "tell"})
			} else {
				_ = notify.Solved(ctx, d.Node, "clean/"+d.Name)
			}
		}
	})
}

// watchSteps looks every hour, and every minute while something is left to do: the page shows these steps to somebody who
// is working through them.
func watchSteps(ctx context.Context, d *node.Daemon, steps *atomic.Pointer[checklist]) {
	before := map[string]bool{}
	for {
		short, cancel := context.WithTimeout(ctx, 2*time.Minute)
		list := diagnosis(short, d.Node, false)
		cancel()
		if ctx.Err() != nil {
			return
		}
		steps.Store(&list)
		pause := time.Hour
		now := map[string]bool{}
		var lines []string
		for _, v := range list {
			if !v.Done {
				pause = time.Minute
			}
			// Once is no trouble: right after a start the gateway may still be on its way.
			if urgent(v) {
				if now[v.Name] = true; before[v.Name] {
					lines = append(lines, v.Name+" — "+v.Do)
				}
			}
		}
		before = now
		key := "doctor/" + d.Name
		if len(now) == 0 {
			_ = notify.Solved(ctx, d.Node, key)
		} else if len(lines) > 0 {
			_ = notify.Report(ctx, d.Node, notify.Trouble{Key: key, Title: "Check " + d.Name, Log: strings.Join(lines, "\n"), Do: "tell"})
		}
		changed := d.News()
		wait := time.After(pause)
		for machines := len(d.Settings().Machines()); ; {
			select {
			case <-ctx.Done():
				return
			case <-changed:
				changed = d.News()
				if len(d.Settings().Machines()) == machines {
					continue
				}
			case <-wait:
			}
			break
		}
	}
}

func urgent(v step) bool {
	return !v.Done && (slices.Contains([]string{"lynk", "lynk-gateway", "T3 service", "Docker engine", "disk", "page certificate"}, v.Name) || v.Name == "temporary folder" || strings.HasPrefix(v.Name, "disk ") || strings.HasPrefix(v.Name, "clock with "))
}

// The hub sees a continuous stream from each peer. An hourly probe alone
// cannot tell a brief disconnect from a machine that has been away for hours.
type delays map[string]time.Time

func (s delays) due(key string, now time.Time, after time.Duration) bool {
	since, ok := s[key]
	return ok && now.Sub(since) >= after
}
func (s delays) observe(ms []settings.Machine, looks map[string]node.Look, now time.Time) (delays, map[string]Problem) {
	next := delays{}
	problems := map[string]Problem{}
	latest := ""
	for _, m := range ms {
		if l, ok := looks[m.Name]; ok && !l.Away && (latest == "" || newer(l.Version, latest)) {
			if versionPattern.MatchString(l.Version) {
				latest = l.Version
			}
		}
	}
	for _, m := range ms {
		l, ok := looks[m.Name]
		away := !ok || l.Away
		key := "away/" + m.Name
		wait := 5 * time.Minute
		issue := Problem{"reach " + m.Name, "check Tailscale and the LYNK service there", false}
		if !away {
			if !newer(latest, l.Version) {
				continue
			}
			key = "behind/" + m.Name
			wait = 24 * time.Hour
			issue = Problem{"old version on " + m.Name, "run lynk admin update --all", false}
		} else if !m.AlwaysOn {
			continue
		}
		next[key] = s[key]
		if next[key].IsZero() {
			next[key] = now
		}
		if next.due(key, now, wait) {
			problems[key] = issue
		}
	}
	return next, problems
}
func monitorPeers(d *node.Daemon, out *atomic.Pointer[[]Problem]) {
	state := delays{}
	readJSON(d.State("delays.json"), &state)
	active := map[string]Problem{}
	d.Every("peer health", 15*time.Second, func(ctx context.Context) error {
		next, current := state.observe(d.Settings().Machines(), d.Looks(), time.Now())
		if !maps.Equal(next, state) {
			if e := node.WriteJSON(d.State("delays.json"), next); e != nil {
				return e
			}
			state = next
		}
		var found []Problem
		for _, k := range slices.Sorted(maps.Keys(current)) {
			p := current[k]
			found = append(found, p)
			if _, ok := active[k]; !ok {
				if notify.Report(ctx, d.Node, notify.Trouble{Key: "doctor/" + k, Title: p.What, Log: p.Do, Do: "tell"}) == nil {
					active[k] = p
				}
			}
		}
		for k := range active {
			if _, ok := current[k]; !ok && notify.Solved(ctx, d.Node, "doctor/"+k) == nil {
				delete(active, k)
			}
		}
		out.Store(&found)
		return nil
	})
}

func answers(ctx context.Context, n *node.Node, name string) bool {
	short, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return n.JSON(short, name, "GET", "/look", nil, nil) == nil
}
func firstOnline(ctx context.Context, n *node.Node) bool {
	for _, m := range n.Settings().Machines() {
		if !m.AlwaysOn || m.Name == n.Settings().Network().Hub {
			continue
		}
		if m.Name == n.Name {
			return true
		}
		if answers(ctx, n, m.Name) {
			return false
		}
	}
	return false
}
func watchHub(d *node.Daemon) {
	var since time.Time
	d.Every("watch hub", 30*time.Second, func(ctx context.Context) error {
		if !d.Me().AlwaysOn || d.IsHub() {
			return nil
		}
		hub := d.Settings().Network().Hub
		key := "hub-away/" + hub
		if answers(ctx, d.Node, hub) {
			since = time.Time{}
			return notify.Solved(ctx, d.Node, key)
		}
		if since.IsZero() {
			since = time.Now()
		}
		if time.Since(since) < 5*time.Minute || !firstOnline(ctx, d.Node) || ctx.Err() != nil {
			return nil
		}
		return notify.Report(ctx, d.Node, notify.Trouble{Key: key, Title: "The hub " + hub + " is away", Log: "It has not answered for five minutes. Sites, crons and projects go on, but no setting can change. Check its power, Tailscale and the LYNK service there. If it is gone for good, run lynk admin recover on another machine.", Do: "tell"})
	})
}
