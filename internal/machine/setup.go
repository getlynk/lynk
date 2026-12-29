package machine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"filippo.io/age"
	"fmt"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/service"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/t3"
	"github.com/getlynk/lynk/internal/telemetry"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

type tailStatus struct {
	BackendState string
	User         map[string]struct{ LoginName string }
	CertDomains  []string
	Self         struct {
		ID, DNSName, HostName string
		UserID                uint64
		TailscaleIPs          []string
	}
}

func tailscale(ctx context.Context) tailStatus {
	var s tailStatus
	b, _ := probe(ctx, "tailscale", "status", "--json")
	_ = json.Unmarshal([]byte(b), &s)
	return s
}
func (s tailStatus) ready() bool {
	return s.BackendState == "Running" && len(s.Self.TailscaleIPs) > 0 && s.Self.ID != ""
}
func (s tailStatus) machine(name string) settings.Machine {
	host := strings.TrimSuffix(s.Self.DNSName, ".")
	if name == "" {
		name, _, _ = strings.Cut(strings.ToLower(host), ".")
	}
	m := settings.Machine{Name: name, Host: host, TailID: s.Self.ID}
	if s.ready() {
		m.Address = s.Self.TailscaleIPs[0]
		m.Person = s.User[fmt.Sprint(s.Self.UserID)].LoginName
	}
	return m
}

type invitation struct {
	Identity node.Identity
	Settings settings.Files
}

// JoinHandler expects the page to enforce its origin and site-host rules and pass the verified client IP in RemoteAddr.
func JoinHandler(d *node.Daemon) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !d.IsHub() || r.Method != "POST" || r.Header.Get("X-Lynk") != "1" {
			http.Error(w, "join through the hub", 403)
			return
		}
		addr := r.RemoteAddr
		if h, _, e := net.SplitHostPort(addr); e == nil {
			addr = h
		}
		ip, e := netip.ParseAddr(addr)
		if e != nil || !tailIP(ip) {
			http.Error(w, "join from Tailscale", 403)
			return
		}
		if id := r.Header.Get("X-Lynk-Network"); id != "" && id != networkID(d.Key) {
			http.Error(w, "different network", 412)
			return
		}
		if r.Header.Get("X-Lynk-Replace") == networkID(d.Key) {
			http.Error(w, "already on this network", 400)
			return
		}
		if term := r.Header.Get("X-Lynk-After"); term != "" {
			old, err := strconv.ParseUint(term, 10, 64)
			if err != nil || d.Settings().Network().Term <= old {
				http.Error(w, "not a newer hub", 400)
				return
			}
		}
		var request settings.Machine
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&request) != nil || settings.GoodName(request.Name) != nil {
			http.Error(w, "choose a short lower-case machine name", 400)
			return
		}
		var who struct {
			Node struct {
				StableID, Name string
				Addresses      []string
			}
			UserProfile struct{ LoginName string }
		}
		b, ok := probe(r.Context(), "tailscale", "whois", "--json", ip.String())
		if !ok || json.Unmarshal([]byte(b), &who) != nil || who.Node.StableID == "" || who.Node.StableID != request.TailID {
			http.Error(w, "could not verify this Tailscale device", 403)
			return
		}
		m := settings.Machine{Name: request.Name, Address: ip.String(), Host: strings.TrimSuffix(who.Node.Name, "."), TailID: who.Node.StableID, Person: who.UserProfile.LoginName, T3: request.T3, AlwaysOn: request.AlwaysOn}
		for _, v := range who.Node.Addresses {
			if p, e := netip.ParsePrefix(v); e == nil && p.Addr().Is4() && tailIP(p.Addr()) && p.Bits() == 32 {
				m.Address = p.Addr().String()
				break
			}
		}
		f, e := d.Save(r.Context(), m.Name, "Join "+m.Name, func(f settings.Files) (map[string]string, error) {
			if old, err := f.Machine(m.Name); err == nil {
				if old.TailID != m.TailID {
					return nil, errors.New("name taken")
				}
				old.Address, old.Host, old.T3 = m.Address, m.Host, m.T3
				m = old
			}
			return map[string]string{"machines/" + m.Name + ".yaml": settings.Encode(m)}, nil
		})
		if e != nil {
			http.Error(w, "could not join. If the name is taken, use --name NAME", 409)
			return
		}
		id := d.Identity
		id.Name = m.Name
		id.Hub = endpoint(d.Me().Address)
		w.Header().Set("Cache-Control", "no-store")
		node.Reply(w, invitation{id, f})
	})
}
func tailIP(ip netip.Addr) bool {
	return netip.MustParsePrefix("100.64.0.0/10").Contains(ip) || netip.MustParsePrefix("fd7a:115c:a1e0::/48").Contains(ip)
}
func endpoint(address string) string {
	if _, _, e := net.SplitHostPort(address); e == nil {
		return address
	}
	return net.JoinHostPort(address, node.Port)
}

// hubName makes the full Tailscale name out of what a person typed: a short name, an address or the page.
func hubName(ctx context.Context, hub string, own settings.Machine) (string, error) {
	hub = strings.TrimSuffix(strings.TrimPrefix(hub, "https://"), "/")
	hub = strings.TrimSuffix(hub, ":8445")
	if !strings.Contains(hub, ".") || net.ParseIP(hub) != nil {
		raw, _ := probe(ctx, "tailscale", "whois", "--json", hub)
		var who struct{ Node struct{ Name string } }
		_ = json.Unmarshal([]byte(raw), &who)
		if who.Node.Name != "" {
			hub = strings.TrimSuffix(who.Node.Name, ".")
		} else {
			_, suffix, _ := strings.Cut(own.Host, ".")
			hub += "." + suffix
		}
	}
	if strings.ContainsAny(hub, "/@?#:") || !strings.HasSuffix(hub, ".ts.net") {
		return "", errors.New("give the hub's full Tailscale DNS name")
	}
	return hub, nil
}

func hubClient(limit time.Duration) *http.Client {
	return &http.Client{Timeout: limit, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// noHub says why a hub could not be reached, and what to do.
func noHub(hub string, err error) error {
	short, _, _ := strings.Cut(hub, ".")
	var dns *net.DNSError
	if errors.As(err, &dns) && dns.IsNotFound {
		return fmt.Errorf("there is no %s in this Tailscale network. The page of your first computer shows the exact line under Add a machine. Both computers must be in the same Tailscale network", short)
	}
	return &cli.Problem{Code: "hub_away", Text: short + " does not answer. Turn it on and check it there before trying again", Later: true, Next: []cli.Next{{Command: "lynk machine doctor", Why: "Run this on " + short}}}
}

// findHub tries the hub before a person goes through all the other steps.
func findHub(ctx context.Context, hub string, own settings.Machine) error {
	name, err := hubName(ctx, hub, own)
	if err != nil {
		return err
	}
	res, err := hubClient(10 * time.Second).Get("https://" + name + ":8445/")
	if err != nil {
		return noHub(name, err)
	}
	res.Body.Close()
	return nil
}
func join(ctx context.Context, hub string, m settings.Machine, n *node.Node, replace bool) (invitation, error) {
	var out invitation
	hub, e := hubName(ctx, hub, m)
	if e != nil {
		return out, e
	}
	origin := "https://" + hub + ":8445"
	b, _ := json.Marshal(m)
	req, e := http.NewRequestWithContext(ctx, "POST", origin+"/api/join", bytes.NewReader(b))
	if e != nil {
		return out, e
	}
	req.Header.Set("X-Lynk", "1")
	if replace {
		req.Header.Set("X-Lynk-Replace", networkID(n.Key))
	} else if n.Key != "" {
		req.Header.Set("X-Lynk-Network", networkID(n.Key))
		if _, e := n.Settings().Machine(n.Name); e == nil {
			req.Header.Set("X-Lynk-After", strconv.FormatUint(n.Settings().Network().Term, 10))
		}
	}
	req.Header.Set("Origin", origin)
	req.Header.Set("Content-Type", "application/json")
	res, e := hubClient(30 * time.Second).Do(req)
	if e != nil {
		return out, noHub(hub, e)
	}
	defer res.Body.Close()
	if res.StatusCode == 412 {
		return out, cli.Fix("different_network", "joining a different network archives this one", "lynk machine join "+hub+" --replace", true)
	}
	if res.StatusCode == 409 {
		return out, errors.New("could not join. If the name is taken, use --name NAME")
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 32<<20)).Decode(&out) != nil || out.Identity.Name != m.Name || out.Identity.Key == "" || out.Settings.Valid(outPaths(out.Settings)) != nil {
		return invitation{}, errors.New("the hub did not accept this join. Check its page and Tailscale access")
	}
	if _, e = age.ParseX25519Identity(out.Identity.Vault); e != nil {
		return invitation{}, errors.New("the hub did not supply a valid vault identity")
	}
	return out, nil
}
func create(ctx context.Context, n *node.Node, m settings.Machine, failureAgent bool) (invitation, error) {
	var a invitation
	pending := n.Config("setup.json")
	target := n.Data("settings")
	if readJSON(pending, &a.Identity) {
		if a.Identity.Name != m.Name || a.Identity.Key == "" || a.Identity.Vault == "" {
			return a, errors.New("check the unfinished setup in the LYNK configuration folder")
		}
		if _, e := os.Stat(target); e == nil {
			repo := settings.Repo{Dir: target}
			a.Settings, e = repo.Load(ctx)
			if e != nil || a.Settings.Network().Hub != m.Name {
				return a, errors.New("check the unfinished settings repository")
			}
			return a, nil
		}
	} else {
		if _, e := os.Stat(target); !os.IsNotExist(e) {
			return a, errors.New("this account already has a settings folder. Check its network identity")
		}
		id, e := age.GenerateX25519Identity()
		if e != nil {
			return a, e
		}
		a.Identity = node.Identity{Name: m.Name, Hub: endpoint(m.Address), Key: node.NewKey(), Vault: id.String()}
		if e = node.WriteJSON(pending, a.Identity); e != nil {
			return a, e
		}
	}
	if e := os.MkdirAll(n.Data(), 0700); e != nil {
		return a, e
	}
	tmp, e := os.MkdirTemp(n.Data(), ".setup-")
	if e != nil {
		return a, e
	}
	defer os.RemoveAll(tmp)
	repo, e := settings.Create(ctx, tmp, settings.Network{Agents: settings.Agents{Off: !failureAgent}, Name: "lynk", Hub: m.Name, TelemetryID: telemetry.NewID(), Owner: m.Person}, m)
	if e != nil {
		return a, e
	}
	a.Settings, e = repo.Load(ctx)
	if e != nil {
		return a, e
	}
	return a, os.Rename(tmp, target)
}

type step struct {
	Why        string `json:"why,omitempty"`
	Command    string `json:"command,omitempty"`
	Unattended bool   `json:"unattended,omitempty"`
	Name       string `json:"name"`
	Done       bool   `json:"done"`
	Do         string `json:"do,omitempty"`
	Fix        bool   `json:"fix,omitempty"`
}
type checklist []step

func (l *checklist) add(name string, ok bool, do string, fix bool) {
	if ok {
		do = ""
		fix = false
	}
	*l = append(*l, step{Name: name, Done: ok, Do: do, Fix: fix})
}
func (l checklist) show(c *cli.Ctx) {
	c.Set("steps", l)
	for _, s := range l {
		if s.Done {
			c.Say("done   %s", s.Name)
		} else {
			c.Attention()
			c.Say("to do  %s — %s", s.Name, s.Do)
		}
	}
}
func setup(c *cli.Ctx) error { return runSetup(c, newGuide(c)) }
func runSetup(c *cli.Ctx, g guide) error {
	if home, _ := os.UserHomeDir(); home != c.Node.Home && (g.terminal || c.Has("--yes")) {
		return errors.New("run setup in the account that will own the services")
	}
	n := c.Node
	hub := c.Text("hub")
	fix := g.terminal || c.Has("--yes")
	replace := c.Has("--replace") && n.Name != ""
	if replace && n.IsHub() && len(n.Settings().Machines()) > 1 {
		return node.Fix("move_hub", "move the hub first", "lynk admin hub MACHINE", true)
	}
	_, missing := n.Settings().Machine(n.Name)
	rejoin := hub != "" && n.Name != "" && (replace || missing != nil)
	m := n.Me()
	failureAgent := true
	if n.Name == "" {
		if g.terminal {
			c.Say("Setting up LYNK on this computer. Enter runs a step, n leaves it for later. Ctrl-C stops, and\n  %s machine setup\ngoes on where you stopped.\n", os.Args[0])
			if !installed("sudo") {
				c.Say("sudo is missing here, and the steps that install programs need it. As root, install it and allow this account to use it, then sign in again.\n")
			}
		}
		choices := struct {
			AlwaysOn, FailureAgent bool
			Hub                    string // joining it was not finished
		}{FailureAgent: true}
		known := readJSON(n.Config("setup-choices.json"), &choices)
		if hub == "" && choices.Hub != "" {
			if g.terminal && !g.ask("Go on with joining "+choices.Hub+"? With n this computer starts a network of its own.", true) {
				choices.Hub, known = "", false
				if c.Err() == nil {
					_ = os.Remove(n.Config("setup-choices.json"))
				}
			}
			hub = choices.Hub
		}
		if !known {
			var f Facts
			new(sampler).system(c, &f, true)
			choices.AlwaysOn = !f.Battery
			if g.terminal {
				if !c.Has("--always-on") {
					choices.AlwaysOn = g.ask("Is this computer always on? Sites and scheduled jobs run on such a one.", choices.AlwaysOn)
				}
				if hub == "" {
					choices.FailureAgent = g.ask("When a scheduled job or a site fails, may an agent look into it? It explains and changes nothing.", true)
				}
			}
		}
		if c.Err() != nil {
			return stopped(c)
		}
		if g.terminal && !known || fix && hub != choices.Hub {
			choices.Hub = hub
			if e := node.WriteJSON(n.Config("setup-choices.json"), choices); e != nil {
				return e
			}
		}
		m.AlwaysOn = c.Has("--always-on") || choices.AlwaysOn
		failureAgent = choices.FailureAgent
		if fix && hub == "" {
			c.Say("LYNK sends anonymous counts, never names or content. Later you can stop it with lynk admin telemetry off.")
		}
	}
	var issue string
	if n.Name != "" && hub != "" && !rejoin {
		existing, _ := n.Settings().Machine(n.Settings().Network().Hub)
		short, _, _ := strings.Cut(existing.Host, ".")
		if !slices.Contains([]string{existing.Name, existing.Address, existing.Host, short}, strings.TrimSuffix(strings.TrimPrefix(hub, "https://"), ":8445")) {
			var next settings.Files
			for _, peer := range n.Settings().Machines() {
				short, _, _ := strings.Cut(peer.Host, ".")
				if slices.Contains([]string{peer.Name, peer.Address, peer.Host, short}, strings.TrimSuffix(strings.TrimPrefix(hub, "https://"), ":8445")) {
					if n.JSON(c, peer.Name, "GET", "/settings", nil, &next) == nil && next.Network().Hub == peer.Name {
						break
					}
					next = settings.Files{}
				}
			}
			if next.Rev == "" && fix {
				invited, e := join(c, hub, m, n, false)
				if e != nil {
					return e
				}
				if invited.Identity.Key != n.Key {
					return errors.New("this machine already belongs to a different network")
				}
				next = invited.Settings
			}
			if next.Rev == "" || next.Network().Term <= n.Settings().Network().Term {
				return errors.New("that is not a newer hub of this network")
			}
			if fix {
				if err := n.JSON(c, n.Name, "POST", "/term", next, nil); err != nil {
					return err
				}
				c.Say("Following %s", next.Network().Hub)
				return nil
			}
		}
	}
	if !replace && n.Name != "" && c.Has("--name") && c.Text("--name") != n.Name {
		return errors.New("this machine already has another name")
	}
	if g.terminal && n.Name == "" && hub != "" {
		g.connected = func() error { return findHub(c, hub, tailscale(c).machine("")) }
	}
	l, e := prerequisites(c, n, m, g)
	if c.Err() != nil {
		return stopped(c)
	}
	if e != nil {
		return e
	}
	s := tailscale(c)
	always := m.AlwaysOn
	m = s.machine(c.Text("--name"))
	m.AlwaysOn = always
	if (n.Name == "" || rejoin) && fix && s.ready() {
		if rejoin && !c.Has("--name") {
			m.Name = n.Name
		}
		if e := settings.GoodName(m.Name); e != nil {
			return fmt.Errorf("%w. Use --name NAME", e)
		}
		status, _ := t3.Look(c, n)
		m.T3 = status.Environment
		var a invitation
		var e error
		if hub != "" {
			a, e = join(c, hub, m, n, replace)
			if e == nil && !replace && n.Key != "" && n.Key != a.Identity.Key {
				return errors.New("different network")
			}
			if e == nil && replace {
				if a.Identity.Key == n.Key {
					return cli.Fix("same_network", "already on this network. Join again without --replace", "lynk machine join "+hub, false)
				}
				dir, err := archiveNetwork(c, n)
				if err != nil {
					return err
				}
				c.Say("Previous network kept in %s", dir)
			}
		} else if gitAvailable(c) {
			a, e = create(c, n, m, failureAgent)
		} else {
			e = errors.New("install Git, then run setup again")
		}
		if e != nil {
			issue = e.Error()
			if rejoin {
				return e
			}
		} else {
			if e = node.WriteJSON(n.Data("settings.json"), a.Settings); e != nil {
				return e
			}
			if e = n.Become(a.Identity); e != nil {
				return e
			}
			_ = os.Remove(n.Config("setup-choices.json"))
			if hub == "" {
				_ = os.Remove(n.Config("setup.json"))
			}
			n, e = node.OpenAt(n.Home)
			if e != nil {
				return e
			}
			c.Node = n
			event := "setup"
			if hub != "" {
				event = "join"
			}
			telemetry.Count(n, event, nil)
		}
	}
	if !replace && n.Name != "" && c.Has("--name") && n.Name != m.Name {
		return errors.New("this machine already has another name")
	}
	if n.Name != "" && fix && c.Has("--always-on") && !n.Me().AlwaysOn {
		_, e := n.Save(c, n.Name, "Stay on", func(f settings.Files) (map[string]string, error) {
			m, e := f.Machine(n.Name)
			if e != nil {
				return nil, e
			}
			m.AlwaysOn = true
			return map[string]string{"machines/" + n.Name + ".yaml": settings.Encode(m)}, nil
		})
		if e != nil {
			return e
		}
		n, e = node.OpenAt(n.Home)
		if e != nil {
			return e
		}
	}
	if issue == "" {
		issue = "run lynk machine setup in a terminal, or with --yes"
		if !s.ready() {
			issue = "sign in to Tailscale first, then run lynk machine setup again"
		}
	}
	serviceFix := fix
	if g.terminal {
		for _, v := range l {
			if v.Name == "lingering" && !v.Done {
				serviceFix = false
			}
		}
	}
	l = append(l, localChecks(c, n, s, fix, serviceFix)...)
	if n.Name != "" {
		l = append(l, peerChecks(c, n, fix)...)
	}
	l.add("network identity", n.Name != "", issue, true)
	if g.terminal {
		c.Say("")
	}
	l.show(c)
	if n.Name == "" {
		return nil
	}
	first, _ := n.Settings().Machine(n.Settings().Network().Hub)
	page := "https://" + first.Host + ":8445"
	c.Set("page", page)
	c.Say("Nightly cleanup removes finished worktrees, old caches and eligible Docker images. Stop it with lynk machine set %s --keep all.", n.Name)
	if !l.done("lynk") || !l.done("lynk-gateway") || !l.done("HTTPS") {
		c.Say("\nThe page will be at %s when the steps above are done.", page)
		return nil
	}
	c.Say("\nThe page is at %s, for every device in your Tailscale network.", page)
	if len(n.Settings().Machines()) == 1 {
		c.Say("\nOnly this computer has your settings, keys and artifacts. For a second copy, and more room for work, run this on another one:\n%s", Installer(first.Host))
	}
	if g.terminal && (runtime.GOOS == "darwin" || os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != "") {
		cmd := exec.CommandContext(c, node.Program(), "admin", "open")
		cmd.Env = n.Env()
		_ = cmd.Run()
	}
	return nil
}

// Installer is the line that brings a new computer into the network of this hub, from nothing.
func Installer(hub string) string {
	return "curl -fsSL " + releases + "/latest/download/install | sh -s -- join " + hub
}
func stopped(c *cli.Ctx) error {
	// As it was called: right after the installation the terminal does not know the bare name yet.
	c.Note("\nStopped. Go on with: %s machine setup", os.Args[0])
	return nil
}
func Unit(n *node.Node, name string) service.Unit {
	verb := "serve"
	if name == "lynk-gateway" {
		verb = "gateway"
		return service.Unit{Name: name, About: "LYNK gateway", Argv: []string{node.Program(), "admin", verb}, Dir: n.Home, Log: n.State("gateway.log")}
	}
	path := os.Getenv("PATH")
	if !slices.Contains(filepath.SplitList(path), n.Data("own/bin")) {
		path = n.Data("own/bin") + ":" + path
	}
	return service.Unit{Name: name, About: "LYNK " + verb, Dir: n.Home, Argv: []string{node.Program(), "admin", verb}, Log: n.State(name + ".log"), Env: map[string]string{"PATH": path}}
}
func inspect(ctx context.Context, n *node.Node, s tailStatus, fix bool) checklist {
	l, _ := prerequisites(ctx, n, n.Me(), guide{})
	return append(l, localChecks(ctx, n, s, fix, fix)...)
}

// finds says whether an ordinary program on this machine reaches address under that name. LYNK itself needs no lookup.
func finds(ctx context.Context, host, address string) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ips, _ := net.DefaultResolver.LookupHost(ctx, host)
	return slices.Contains(ips, address)
}
func ownName(host, address string) string {
	return "apps here cannot look up " + host + ". Turn on Tailscale DNS, or add this line to /etc/hosts: " + address + " " + host
}
func localChecks(ctx context.Context, n *node.Node, s tailStatus, fix, serviceFix bool) checklist {
	var l checklist
	if problem := n.MoveProblem(); problem != "" {
		l.add("hub move", false, problem, false)
	}
	if _, err := os.Stat(n.Data("backup-overdue")); n.IsHub() && err == nil {
		l.add("hub backup overdue", false, "check lynk admin backup --status", false)
	}
	if _, err := os.Stat(n.Data("hub-conflict")); err == nil {
		l.add("hub conflict", false, "two hubs have the same term. Recover one checked copy with admin recover --force", false)
	}
	m := n.Me()
	if n.Name != "" {
		if home, _ := os.UserHomeDir(); home != n.Home {
			serviceFix = false
			fix = false
		}
		status, _ := t3.Look(ctx, n)
		if fix {
			if err := reconcile(ctx, n, s, status.Environment); err == nil {
				m = n.Me()
			}
		}
		if status.Environment != "" {
			l.add("T3 environment", status.Environment == m.T3, "run lynk machine doctor --fix", true)
		}
		l.add("Tailscale device", m.TailID == s.Self.ID && s.ready(), "check the Tailscale account on this device", false)
		l.add("Tailscale name and address", s.machine(n.Name).Host == m.Host && s.machine(n.Name).Address == m.Address, "check Tailscale and run lynk machine doctor --fix", true)
		if apps, _ := filepath.Glob(n.Data("sites", "*", "app.env")); len(apps) > 0 {
			l.add("apps find LYNK", finds(ctx, m.Host, m.Address), ownName(m.Host, m.Address), false)
		}
		setupTools(ctx, n, status, fix, &l)
		for _, name := range []string{"lynk", "lynk-gateway"} {
			var err error
			if serviceFix {
				err = service.Install(ctx, Unit(n, name))
			}
			state, _ := service.Look(ctx, name)
			do := "run lynk machine doctor --fix"
			if err != nil {
				do = err.Error()
			}
			l.add(name, state.Running && err == nil, do, true)
		}
		checkVersions(ctx, n, &l, serviceFix)
		e := agents(ctx, n, !fix, false)
		do := ""
		if e != nil { // names the files
			do = "move files of your own away, then run lynk admin agents. " + strings.ReplaceAll(e.Error(), "\n", ", ")
		}
		l.add("agent instructions", e == nil, do, true)
	}
	ms := n.Settings().Machines()
	if len(ms) == 0 { // no network yet
		return l
	}
	l.add("always-on machine", slices.ContainsFunc(ms, func(m settings.Machine) bool { return m.AlwaysOn }), "run lynk machine set NAME --always-on yes", false)
	return l
}
