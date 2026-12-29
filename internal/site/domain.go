package site

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/hook"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/service"
	"github.com/getlynk/lynk/internal/settings"
	"golang.org/x/term"
)

type dnsRecord struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Value string `json:"value"`
}
type domainCheck struct {
	Record, Problem string
	DNS             []dnsRecord
	Ports           []int
}

func askDomain(c *cli.Ctx, g *settings.Network) error {
	if !c.Has("base") || c.Has("--gateway") && c.Has("--route") {
		return nil
	}
	file, ok := c.In.(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) || c.JSON || c.Text("--token-file") == "-" {
		var missing []string
		if !c.Has("--route") {
			missing = append(missing, "--route port|tunnel")
		}
		if !c.Has("--gateway") {
			missing = append(missing, "--gateway MACHINE")
		}
		return errors.New("add " + strings.Join(missing, " and "))
	}
	return promptDomain(c, g)
}
func promptDomain(c *cli.Ctx, g *settings.Network) error {
	reader := bufio.NewReader(c.In)
	if !c.Has("--route") {
		c.Note("port forwards TCP 80 and 443 to your gateway. tunnel uses Cloudflare without opening ports. Which route?")
		line, e := reader.ReadString('\n')
		if e != nil {
			return e
		}
		g.Route = strings.TrimSpace(line)
	}
	if !c.Has("--gateway") {
		c.Note("Which machine stays on to serve public sites? [Enter for %s]", g.Hub)
		line, e := reader.ReadString('\n')
		if e != nil {
			return e
		}
		g.Gateway = strings.TrimSpace(line)
		if g.Gateway == "" {
			g.Gateway = g.Hub
		}
	}
	return nil
}

func domain(c *cli.Ctx) error {
	f, err := c.Node.Newest(c)
	if err != nil {
		return err
	}
	g := f.Network()
	for k, v := range map[string]*string{"base": &g.Domain, "--route": &g.Route, "--gateway": &g.Gateway} {
		if c.Has(k) {
			*v = c.Text(k)
		}
	}
	if e := askDomain(c, &g); e != nil {
		return e
	}
	if !domainOK(g.Domain) || g.Route != "tunnel" && g.Route != "port" {
		return errors.New("use site domain BASE --route port|tunnel --gateway MACHINE")
	}
	if _, err = f.Machine(g.Gateway); err != nil {
		return err
	}
	next := settings.Files{Data: maps.Clone(f.Data)}
	next.Data["network.yaml"] = settings.Encode(g)
	if err := checkDomain(next); err != nil {
		return err
	}
	var body io.Reader
	if file := c.Text("--token-file"); file != "" {
		if g.Route != "tunnel" {
			return errors.New("a token is only for a tunnel")
		}
		if file == "-" {
			body = c.In
		} else {
			in, e := os.Open(file)
			if e != nil {
				return e
			}
			defer in.Close()
			body = in
		}
	}
	res, err := c.Node.Peer(c, g.Gateway, "POST", "/site/domain?route="+g.Route+"&base="+g.Domain, nil, body)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var result domainCheck
	if err = json.NewDecoder(res.Body).Decode(&result); err != nil {
		return err
	}
	c.Say("%s", result.Record)
	c.Set("dns", result.DNS)
	c.Set("ports", result.Ports)
	if result.Problem != "" {
		c.Say("%s", result.Problem)
		c.Attention()
		return nil
	}
	if g.Domain != f.Network().Domain || g.Route != f.Network().Route || g.Gateway != f.Network().Gateway {
		f, err = c.Node.Save(c, c.By, "public site addresses", func(now settings.Files) (map[string]string, error) {
			if now.Data["network.yaml"] != f.Data["network.yaml"] {
				return nil, errors.New("network changed. Try again")
			}
			return map[string]string{"network.yaml": settings.Encode(g)}, nil
		})
		if err != nil {
			return err
		}
	}
	check, cancel := context.WithTimeout(c, 10*time.Second)
	defer cancel()
	ips, e := net.DefaultResolver.LookupHost(check, "lynk-check."+g.Domain)
	if e != nil {
		c.Say("Wildcard DNS is not visible here yet. Check the record above.")
		c.Attention()
	} else {
		c.Say("DNS from %s  %s", c.Node.Name, strings.Join(ips, ", "))
	}
	for _, s := range All(f) {
		if !s.Public || !active(s) {
			continue
		}
		address := Address(f, s)
		until, e := certificate(check, address)
		if e != nil {
			c.Say("%s cannot be reached over HTTPS. Check DNS, the firewall and gateway logs.", address)
			c.Attention()
			continue
		}
		req, _ := http.NewRequestWithContext(check, "GET", address+s.Health, nil)
		resp, e := probe.Do(req)
		if e != nil {
			c.Say("%s did not answer", address)
			c.Attention()
			continue
		}
		resp.Body.Close()
		c.Say("%s  %s  certificate until %s", address, resp.Status, until.Format(time.DateOnly))
		if resp.StatusCode >= 400 && !(resp.StatusCode == 401 && s.Password != "") {
			c.Attention()
		}
	}
	return nil
}
func (m *manager) setup(w http.ResponseWriter, r *http.Request) {
	g := r.URL.Query()
	base := g.Get("base")
	if !domainOK(base) {
		http.Error(w, "check the base domain", 400)
		return
	}
	result := domainCheck{DNS: []dnsRecord{}, Ports: []int{}}
	switch g.Get("route") {
	case "port":
		result.Ports = []int{80, 443}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", "https://api.ipify.org", nil)
		res, err := probe.Do(req)
		if err == nil {
			defer res.Body.Close()
			b, _ := io.ReadAll(io.LimitReader(res.Body, 64))
			if ip := net.ParseIP(strings.TrimSpace(string(b))); ip != nil {
				result.DNS = []dnsRecord{{"*." + base, "A", ip.String()}}
				result.Record = fmt.Sprintf("*.%s  A  %s   Forward TCP ports 80 and 443 to %s.", base, ip, m.Name)
			}
		}
		if result.Record == "" {
			result.Problem = "Could not find the public IPv4 address. Check internet access and retry."
		}
		netcfg := m.Settings().Network()
		if netcfg.Gateway != m.Name || netcfg.Route != "port" || !hasPublic(m.Settings()) {
			for _, port := range []string{":80", ":443"} {
				l, e := net.Listen("tcp", port)
				if e != nil {
					if errors.Is(e, os.ErrPermission) {
						result.Problem = portAdvice(port)
					} else {
						result.Problem = port + " is busy. Free it or use --route tunnel."
					}
					break
				}
				l.Close()
			}
		}
	case "tunnel":
		path := m.Config("tunnel-token")
		b, err := io.ReadAll(io.LimitReader(r.Body, 16384))
		if err != nil {
			http.Error(w, "cannot read token", 400)
			return
		}
		b = []byte(strings.TrimSpace(string(b)))
		fresh := len(b) > 0
		if !fresh {
			b = fileBytes(path)
		}
		raw, _ := base64.StdEncoding.DecodeString(string(b))
		var token struct {
			ID string `json:"t"`
		}
		if json.Unmarshal(raw, &token) != nil || !serviceName.MatchString(token.ID) {
			result.Problem = "Create a cloudflared tunnel in Cloudflare, add *." + base + " to http://" + local(tunnelPort) + " and repeat with --token-file FILE."
		} else {
			result.DNS = []dnsRecord{{"*." + base, "CNAME", token.ID + ".cfargotunnel.com"}}
			result.Record = fmt.Sprintf("*.%s  CNAME  %s.cfargotunnel.com (proxied). Send *.%s to http://%s.", base, token.ID, base, local(tunnelPort))
			bin, e := exec.LookPath("cloudflared")
			if e != nil {
				result.Problem = "Install cloudflared on " + m.Name + " and retry."
			} else {
				if fresh {
					if e = node.WriteFile(path, b); e != nil {
						http.Error(w, "cannot save tunnel token", 500)
						return
					}
				}
				e = install(r.Context(), service.Unit{Name: "lynk-tunnel", About: "LYNK public tunnel", Argv: []string{bin, "tunnel", "--no-autoupdate", "run", "--token-file", path}, Dir: m.Home, Log: m.State("tunnel.log")})
				if e != nil {
					result.Problem = "Could not start lynk-tunnel. Check the service logs."
				}
			}
		}
	default:
		http.Error(w, "choose port or tunnel", 400)
		return
	}
	node.Reply(w, result)
}
func localHooks(f settings.Files, name string) bool {
	for _, h := range f.Hooks() {
		if h.On == name {
			return true
		}
	}
	return false
}
func domainHooks(f settings.Files) bool {
	for _, h := range f.Hooks() {
		if h.Via == hook.Domain {
			return true
		}
	}
	return false
}
func hookSite(f settings.Files) string {
	for _, s := range All(f) {
		if s.Public && strings.EqualFold(publicName(f, s), hook.Host(f)) {
			return s.Name
		}
	}
	return ""
}
func checkDomain(f settings.Files) error {
	g := f.Network()
	if x := g.Funnel; x != nil {
		if _, err := f.Machine(x.On); err != nil {
			return err
		}
		if x.Port != 443 && x.Port != 10000 {
			return errors.New("choose 443 or 10000 for Funnel")
		}
		if g.Route == "port" && g.Gateway == x.On && x.Port == 443 {
			return cli.Fix("funnel_busy", fmt.Sprintf("Funnel uses 443 on %s. Use --route tunnel or another gateway. Once the domain works, move each Funnel hook to free 443", x.On), "lynk hook public NAME", true)
		}
	}
	for _, h := range f.Hooks() {
		if h.Via == hook.Funnel && g.Funnel == nil {
			return fmt.Errorf("hook %s still needs Funnel. Give it another address first", h.Name)
		}
	}
	if !domainHooks(f) {
		return nil
	}
	if !domainOK(hook.Host(f)) || g.Route != "port" && g.Route != "tunnel" {
		return errors.New("public hooks need a domain and a route")
	}
	if _, err := f.Machine(g.Gateway); err != nil {
		return err
	}
	if name := hookSite(f); name != "" {
		return fmt.Errorf("%s belongs to site %s. Give the site another address first", hook.Host(f), name)
	}
	return nil
}

func hasPublic(f settings.Files) bool {
	if domainHooks(f) {
		return true
	}
	for _, s := range All(f) {
		if s.Public && active(s) {
			return true
		}
	}
	return false
}

func portAdvice(port string) string {
	return "Linux denied " + port + ". Use --route tunnel, or allow all local users to bind ports 80 and above. Run once on the gateway:\n" + `sudo sh -c 'echo net.ipv4.ip_unprivileged_port_start=80 > /etc/sysctl.d/90-lynk.conf && sysctl -p /etc/sysctl.d/90-lynk.conf'`
}
