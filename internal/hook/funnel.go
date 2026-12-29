package hook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

var funnelAddr = net.JoinHostPort("127.0.0.1", strconv.Itoa(FunnelPort))

type funnelCheck struct {
	Port    int
	Problem string
	Approve bool
}

func prepareFunnel(ctx context.Context, n *node.Node, f settings.Files) (settings.Funnel, error) {
	g := f.Network()
	at := settings.Funnel{On: g.Hub}
	if g.Funnel != nil {
		at = *g.Funnel
	}
	var check funnelCheck
	ask, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := n.JSON(ask, at.On, "GET", "/hook/funnel", nil, &check); err != nil {
		return at, err
	}
	if check.Approve {
		if c, ok := ctx.(*cli.Ctx); ok {
			c.Say("%s", check.Problem)
			return at, cli.Exit(3)
		}
		return at, fmt.Errorf("%s: %w", check.Problem, cli.Exit(3))
	}
	if check.Problem != "" {
		return at, errors.New(check.Problem)
	}
	if check.Port != 443 && check.Port != 10000 || at.Port != 0 && at.Port != check.Port {
		return at, errors.New("Funnel settings changed. Try again")
	}
	at.Port = check.Port
	return at, nil
}

type serveConfig struct {
	TCP        map[int]json.RawMessage
	Foreground map[string]serveConfig
	Web        map[string]struct {
		Handlers map[string]struct{ Proxy string }
	}
}

func (s serveConfig) busy(port int) bool {
	if _, ok := s.TCP[port]; ok {
		return true
	}
	for _, fg := range s.Foreground {
		if fg.busy(port) {
			return true
		}
	}
	return false
}

func (s serveConfig) ours(port int) bool {
	for _, fg := range s.Foreground {
		if _, ok := fg.TCP[port]; !ok {
			continue
		}
		for host, web := range fg.Web {
			if strings.HasSuffix(host, ":"+strconv.Itoa(port)) && web.Handlers["/"].Proxy == "http://"+funnelAddr {
				return true
			}
		}
	}
	return false
}

type capabilities map[string]json.RawMessage

func (caps capabilities) allows(port int) bool {
	if _, ok := caps["https"]; !ok {
		return false
	}
	if _, ok := caps["funnel"]; !ok {
		return false
	}
	for attr := range caps {
		raw, ok := strings.CutPrefix(attr, "https://tailscale.com/cap/funnel-ports?")
		if !ok {
			continue
		}
		query, err := url.ParseQuery(raw)
		if err != nil {
			continue
		}
		for part := range strings.SplitSeq(query.Get("ports"), ",") {
			low, high, ranged := strings.Cut(part, "-")
			if !ranged {
				high = low
			}
			a, e1 := strconv.ParseUint(low, 10, 16)
			b, e2 := strconv.ParseUint(high, 10, 16)
			if e1 == nil && e2 == nil && int(a) <= port && port <= int(b) {
				return true
			}
		}
	}
	return false
}

func tailscaleJSON(ctx context.Context, dst any, args ...string) error {
	cmd := node.Tailscale(ctx, args...)
	cmd.WaitDelay = time.Second
	b, err := cmd.Output()
	if err != nil {
		var e *exec.ExitError
		if errors.As(err, &e) && len(e.Stderr) > 0 {
			return errors.New(diagnostic(e.Stderr))
		}
		return err
	}
	return json.Unmarshal(b, dst)
}

func probeFunnel(ctx context.Context, n *node.Node) funnelCheck {
	port := 0
	if at := n.Settings().Network().Funnel; at != nil && at.On == n.Name {
		port = at.Port
	}
	return checkFunnel(ctx, n, port, false)
}

// A saved port never moves. Only the preflight for another hook can
// reuse our own session. Starting a session always requires a free port.
func checkFunnel(ctx context.Context, n *node.Node, port int, starting bool) funnelCheck {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var status struct {
		Self struct {
			ID     string
			CapMap capabilities
		}
	}
	if err := tailscaleJSON(ctx, &status, "status", "--json"); err != nil {
		return funnelCheck{Problem: fmt.Sprintf("Check Tailscale on %s. %v", n.Name, err)}
	}
	approval := func() funnelCheck {
		link := "https://login.tailscale.com/f/funnel"
		if status.Self.ID != "" {
			link += "?node=" + url.QueryEscape(status.Self.ID)
		}
		return funnelCheck{Approve: true, Problem: fmt.Sprintf("Funnel needs permission on %s. Open %s and approve it, then run this again", n.Name, link)}
	}
	caps := status.Self.CapMap
	if port != 0 && !caps.allows(port) || !caps.allows(443) && !caps.allows(10000) {
		return approval()
	}
	var serve serveConfig
	if err := tailscaleJSON(ctx, &serve, "serve", "status", "--json"); err != nil {
		return funnelCheck{Problem: fmt.Sprintf("Check tailscale serve status on %s. %v", n.Name, err)}
	}
	if !starting {
		if port != 0 && serve.ours(port) {
			return funnelCheck{Port: port}
		}
		l, err := net.Listen("tcp", funnelAddr)
		if err != nil {
			return funnelCheck{Problem: fmt.Sprintf("Port %d is busy on %s. Free it first", FunnelPort, n.Name)}
		}
		l.Close()
	}
	ports := []int{443, 10000}
	if port != 0 {
		ports = []int{port}
	}
	var busy []string
	for _, p := range ports {
		if p != 443 && p != 10000 {
			return funnelCheck{Problem: "Only ports 443 and 10000 can be used for hooks through Funnel"}
		}
		if serve.busy(p) {
			busy = append(busy, fmt.Sprintf("Tailscale Serve already uses %d", p))
		} else if answers(ctx, n.Me().Address, p) {
			busy = append(busy, fmt.Sprintf("something already listens on %d", p))
		} else if !caps.allows(p) {
			return approval()
		} else {
			return funnelCheck{Port: p}
		}
	}
	return funnelCheck{Problem: fmt.Sprintf("On %s, %s. Free a port or use a domain", n.Name, strings.Join(busy, " and "))}
}

func answers(ctx context.Context, addr string, port int) bool {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		addr = host
	}
	for _, host := range []string{addr, "127.0.0.1", "::1"} {
		dial := net.Dialer{Timeout: 300 * time.Millisecond}
		if c, err := dial.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port))); err == nil {
			c.Close()
			return true
		}
	}
	return false
}

func wantedFunnel(n *node.Node) int {
	f := n.Settings()
	at := f.Network().Funnel
	if at == nil || at.On != n.Name || at.Port != 443 && at.Port != 10000 {
		return 0
	}
	if slices.ContainsFunc(f.Hooks(), func(h settings.Hook) bool { return h.Via == Funnel }) {
		return at.Port
	}
	return 0
}

// KeepFunnel holds the loopback origin until the foreground session ends.
// A settings change interrupts the wait, also during backoff.
func KeepFunnel(ctx context.Context, home string, problem func(string)) {
	var retry time.Time
	var delay time.Duration
	var port int
	for ctx.Err() == nil {
		n, err := node.OpenAt(home)
		want := 0
		if err == nil {
			want = wantedFunnel(n)
		}
		if want != port {
			port = want
			retry, delay = time.Time{}, 0
			problem("")
		}
		if port != 0 && time.Now().After(retry) {
			started := time.Now()
			err = serveFunnel(ctx, n, port, problem)
			if err == nil {
				continue
			}
			problem(err.Error())
			if time.Since(started) > time.Minute {
				delay = 0
			}
			delay = min(time.Minute, max(time.Second, delay*2))
			retry = time.Now().Add(delay)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func serveFunnel(ctx context.Context, n *node.Node, port int, problem func(string)) error {
	l, err := net.Listen("tcp", funnelAddr)
	if err != nil {
		return fmt.Errorf("cannot listen on %s. Free port %d", funnelAddr, FunnelPort)
	}
	defer l.Close()
	// The child inherits a copy so SIGKILL of the gateway cannot release
	// 8944 while the CLI is still serving it. EOF on stdin ends the child.
	held, err := l.(*net.TCPListener).File()
	if err != nil {
		return err
	}
	defer held.Close()
	server := http.Server{Handler: Handler(n.Home, Funnel), ReadTimeout: readTimeout, MaxHeaderBytes: HeaderLimit}
	defer server.Close()
	stopped := make(chan error, 1)
	cmd := exec.Command(node.Program(), "admin", "hook-funnel")
	cmd.Env = n.Env()
	cmd.ExtraFiles = []*os.File{held}
	var out boundedOutput
	cmd.Stderr = &out
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer pipe.Close()
	if err = cmd.Start(); err != nil {
		return err
	}
	// Passing a TCPListener.File through os/exec calls Fd, which puts
	// the shared socket in blocking mode. Restore it before Accept.
	if err := syscall.SetNonblock(int(held.Fd()), true); err != nil {
		pipe.Close()
		cmd.Wait()
		return err
	}
	go func() { stopped <- server.Serve(l) }()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			if msg := diagnostic(out); msg != "" {
				return errors.New(msg)
			}
			if err != nil {
				return fmt.Errorf("Funnel stopped. %w", err)
			}
			return errors.New("Funnel stopped. Check Tailscale")
		case <-ctx.Done():
			pipe.Close()
			<-done
			return nil
		case err := <-stopped:
			pipe.Close()
			<-done
			return err
		case <-tick.C:
			next, err := node.OpenAt(n.Home)
			if err != nil || wantedFunnel(next) != port {
				pipe.Close()
				<-done
				return nil
			}
			problem("")
		}
	}
}

// FunnelChild ties the CLI's lifetime to a pipe instead of a Linux-only
// parent death signal. tailscaled removes the session on IPN bus disconnect.
func FunnelChild(c *cli.Ctx) error {
	file := os.NewFile(3, "hook listener")
	if file == nil {
		return errors.New("no hook listener")
	}
	defer file.Close()
	l, err := net.FileListener(file)
	if err != nil {
		return err
	}
	defer l.Close()
	port := wantedFunnel(c.Node)
	if l.Addr().String() != funnelAddr || port == 0 {
		return errors.New("no Funnel listener for this machine")
	}
	ctx, cancel := context.WithCancel(c)
	defer cancel()
	go func() { io.Copy(io.Discard, c.In); cancel() }()
	if check := checkFunnel(ctx, c.Node, port, true); check.Problem != "" {
		return errors.New(check.Problem)
	}
	cmd := node.Tailscale(ctx, "funnel", "--https="+strconv.Itoa(port), "http://"+funnelAddr)
	var out boundedOutput
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	if ctx.Err() != nil {
		return nil
	}
	if msg := diagnostic(out); msg != "" {
		return errors.New(msg)
	}
	if err != nil {
		return fmt.Errorf("Tailscale Funnel stopped. %w", err)
	}
	return errors.New("Funnel stopped. Check Tailscale")
}

type boundedOutput []byte

func (b *boundedOutput) Write(p []byte) (int, error) {
	*b = append(*b, p[:min(len(p), 4096-len(*b))]...)
	return len(p), nil
}
func diagnostic(b []byte) string {
	return strings.Join(strings.Fields(string(b[:min(len(b), 4096)])), " ")
}
