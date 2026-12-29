package project

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cli"
)

// Check local services only. An address from an env file can contain
// credentials or point at production. Neither is used for a probe.
func serviceAddress(s Service, env map[string]string) (address string, remote bool) {
	if s.Env == "" {
		return net.JoinHostPort("127.0.0.1", strconv.Itoa(s.Port)), false
	}
	raw := value(env[s.Env])
	if !strings.Contains(raw, "://") {
		raw = "tcp://" + raw
	}
	u, e := url.Parse(raw)
	if e != nil || u.Hostname() == "" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		host = "127.0.0.1"
	}
	if !net.ParseIP(host).IsLoopback() {
		return "", true
	}
	port := u.Port()
	if port == "" {
		switch u.Scheme {
		case "postgres", "postgresql":
			port = "5432"
		case "http":
			port = "80"
		case "https":
			port = "443"
		default:
			return "", false
		}
	}
	return net.JoinHostPort(host, port), false
}

func serviceUp(ctx context.Context, addr, check string) bool {
	if addr == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if strings.HasPrefix(check, "/") {
		r, e := http.NewRequestWithContext(ctx, "GET", "http://"+addr+check, nil)
		if e != nil {
			return false
		}
		client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, e := client.Do(r)
		if e != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode >= 200 && res.StatusCode < 500
	}
	conn, e := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if e != nil {
		return false
	}
	defer conn.Close()
	if check == "" {
		return true
	}
	if check != "postgres" {
		return false
	}
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	// Postgres SSLRequest has no user, password or database name.
	if _, e = conn.Write([]byte{0, 0, 0, 8, 4, 210, 22, 47}); e != nil {
		return false
	}
	var response [1]byte
	_, e = io.ReadFull(conn, response[:])
	return e == nil && (response[0] == 'S' || response[0] == 'N')
}

func checkServices(c *cli.Ctx, p Project, root string) []string {
	var issues []string
	env := map[string]string{}
	for _, s := range p.Services {
		if s.Env != "" {
			for _, file := range envFiles(c, p, root, book{}) {
				if text, _, e := readPrivate(c, root, file); e == nil {
					if m, e := values(text); e == nil {
						maps.Copy(env, m)
					}
				}
			}
			break
		}
	}
	up := map[string]bool{}
	for _, s := range p.Services {
		addr, remote := serviceAddress(s, env)
		if remote {
			continue
		}
		if addr == "" {
			issues = append(issues, fmt.Sprintf("%s was not checked. Check %s in the env file", s.Name, s.Env))
			continue
		}
		up[s.Name] = serviceUp(c, addr, s.Check)
		if up[s.Name] {
			c.Say("%s is up", s.Name)
			continue
		}
		msg := s.Name + " does not answer"
		if s.Start != "" {
			msg += ". Start it with " + strings.ReplaceAll(s.Start, "{main}", p.dir(c.Node))
		}
		issues = append(issues, msg)
	}
	if len(up) > 0 {
		c.Set("services", up)
	}
	var busy []int
	for _, port := range slices.Sorted(maps.Keys(p.Ports)) {
		if answers(port) {
			busy = append(busy, port)
			c.Say("Port %d (%s) is busy. Another copy may be running.", port, p.Ports[port])
		}
	}
	if len(busy) > 0 {
		c.Set("busy", busy)
	}
	return issues
}

func ready(c *cli.Ctx) error {
	root, e := rootOf(c, c.Dir)
	if e != nil {
		return e
	}
	p, known := Of(c, c.Node, root)
	if p.liveMain(c, c.Node, root) {
		c.Say("Live services run from %s. Nothing changed. Use a worktree.", root)
		c.Set("live", true)
		return nil
	}
	done, e := lock(c, c.Node, "ready:"+root)
	if e != nil {
		return e
	}
	defer done()
	var issues []string
	if known {
		if e = prepareEnv(c, p, root); e != nil {
			issues = append(issues, "Keys: "+e.Error())
		}
	}
	packages := install(c, c.Node, p, root, c.Has("--fresh"))
	if known && p.Database != nil && !p.mainCheckout(c, c.Node, root) {
		if e = prepareDB(c, p, root); e != nil {
			issues = append(issues, "Database: "+e.Error())
		}
	}
	issues = append(issues, checkServices(c, p, root)...)
	if len(issues) > 0 {
		c.Set("problems", issues)
		c.Attention()
		for _, msg := range issues {
			c.Say("%s", msg)
		}
	}
	if packages != nil {
		return packages
	}
	c.Say("Checked %s", root)
	return nil
}
