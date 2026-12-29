//go:build linux

package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const socket = "/var/run/tailscale/tailscaled.sock"

type tailnode struct {
	Key, Operator string
	Up            bool
}
type creds struct{}

// tailscaled is the daemon. Its state survives a restart, the address and the routes do not.
func tailscaled() error {
	const file = "/var/lib/tailscale/state.json"
	var mu sync.Mutex
	var me tailnode
	var now network
	load(file, &me)
	if me.Key == "" {
		me.Key = rand.Text()
	}
	ip := func(args ...string) { _ = exec.Command("ip", args...).Run() }
	applied := "" // browsers drop their connections whenever an address or a route is touched
	ip("link", "add", "tailscale0", "type", "bridge")
	ip("link", "set", "tailscale0", "up")
	// Only the test's own server, never the real one that has this name.
	own := x509.NewCertPool()
	ca, err := os.ReadFile("/test-ca.crt")
	if err != nil || !own.AppendCertsFromPEM(ca) {
		return fmt.Errorf("no test authority: %w", err)
	}
	c := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: own}}}
	sync := func() error {
		mu.Lock()
		state := me
		mu.Unlock()
		if !state.Up {
			ip("addr", "flush", "dev", "tailscale0")
			mu.Lock()
			now = network{}
			mu.Unlock()
			applied = ""
			return nil
		}
		host, _ := os.Hostname()
		conn, err := net.Dial("udp", "controlplane.tailscale.com:443")
		if err != nil {
			return err
		}
		lan := conn.LocalAddr().(*net.UDPAddr).IP.String()
		conn.Close()
		var next network
		if err := call(c, control+"/map", device{Key: state.Key, Name: strings.ToLower(host), LAN: lan}, &next); err != nil {
			return err
		}
		self := next.Devices[0]
		_, cut := os.Stat("/run/tailscale/cut") // a test cuts the network with this file
		want := fmt.Sprint(self.IP, cut == nil)
		for _, d := range next.Devices {
			want += " " + d.ID + d.LAN
		}
		if want != applied {
			ip("addr", "replace", self.IP+"/32", "dev", "tailscale0")
			ip("addr", "replace", self.IP6+"/128", "dev", "tailscale0")
			for _, d := range next.Devices[1:] {
				if d.ID == self.ID {
					continue
				}
				ip("route", "del", d.IP+"/32")
				if cut == nil {
					ip("route", "add", "blackhole", d.IP+"/32")
				} else {
					ip("route", "add", d.IP+"/32", "via", d.LAN, "src", self.IP)
				}
			}
			applied = want
		}
		mu.Lock()
		now = next
		mu.Unlock()
		return magicDNS(next.Devices[1:])
	}
	go func() {
		for {
			if err := sync(); err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
			time.Sleep(time.Second)
		}
	}()
	status := func() map[string]any {
		mu.Lock()
		defer mu.Unlock()
		if len(now.Devices) == 0 {
			s := "NeedsLogin"
			if me.Up {
				s = "Starting"
			}
			return map[string]any{"BackendState": s, "Self": map[string]any{"HostName": "", "TailscaleIPs": nil}, "CertDomains": nil}
		}
		line := func(d device) map[string]any {
			return map[string]any{"ID": d.ID, "HostName": d.Name, "DNSName": d.Name + "." + suffix + ".", "OS": "linux", "UserID": 1,
				"TailscaleIPs": []string{d.IP, d.IP6}, "Online": time.Since(d.Seen) < 5*time.Second}
		}
		out := map[string]any{"Version": "1.106.6", "BackendState": "Running", "Self": line(now.Devices[0]), "MagicDNSSuffix": suffix,
			"User": map[string]any{"1": map[string]any{"ID": 1, "LoginName": "someone@example.com"}}, "CertDomains": nil}
		if now.HTTPS {
			out["CertDomains"] = []string{now.Devices[0].Name + "." + suffix}
		}
		if now.HTTPS && now.Funnel {
			out["Self"].(map[string]any)["CapMap"] = map[string]any{"https": nil, "funnel": nil, "https://tailscale.com/cap/funnel-ports?ports=443,8443,10000": nil}
		}
		peers := map[string]any{}
		for _, d := range now.Devices[1:] {
			if d.ID != now.Devices[0].ID {
				peers["nodekey:"+d.ID] = line(d)
			}
		}
		out["Peer"] = peers
		return out
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/localapi/v0/status", func(w http.ResponseWriter, r *http.Request) { reply(w, status()) })
	mux.HandleFunc("/localapi/v0/whois", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		addr := r.URL.Query().Get("addr")
		if net.ParseIP(addr) == nil {
			http.Error(w, "invalid 'addr' parameter", 400)
			return
		}
		for _, d := range now.Devices {
			if d.IP == addr || d.IP6 == addr {
				reply(w, map[string]any{"Node": map[string]any{"StableID": d.ID, "Name": d.Name + "." + suffix + ".", "Addresses": []string{d.IP + "/32", d.IP6 + "/128"},
					"Hostinfo": map[string]any{"Hostname": d.Name}}, "UserProfile": map[string]any{"LoginName": "someone@example.com"}})
				return
			}
		}
		http.Error(w, "no match for IP:port", 404)
	})
	mux.HandleFunc("/localapi/v0/prefs", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		reply(w, map[string]any{"OperatorUser": me.Operator, "WantRunning": me.Up})
	})
	// Only root and the operator may do these.
	guarded := func(f http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			uid, _ := r.Context().Value(creds{}).(uint32)
			u, _ := user.LookupId(fmt.Sprint(uid))
			mu.Lock()
			ok := uid == 0 || u != nil && u.Username == me.Operator
			mu.Unlock()
			if !ok {
				http.Error(w, "Access denied", 403)
				return
			}
			f(w, r)
		}
	}
	mux.HandleFunc("/localapi/v0/cert/{name}", guarded(func(w http.ResponseWriter, r *http.Request) {
		res, err := c.Get(control + "/cert/" + r.PathValue("name"))
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer res.Body.Close()
		w.WriteHeader(res.StatusCode)
		_, _ = io.Copy(w, res.Body)
	}))
	// A public port in the foreground: open as long as the command that asked for it is connected.
	sessions := map[string]string{} // port to target
	mux.HandleFunc("/localapi/v0/serve", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]any{}
		load("/run/tailscale/serve.json", &out) // what a test had set up in the background
		foreground := map[string]any{}
		for port, target := range sessions {
			host := now.Devices[0].Name + "." + suffix + ":" + port
			foreground["session"+port] = map[string]any{"TCP": map[string]any{port: map[string]any{"HTTPS": true}}, "AllowFunnel": map[string]any{host: true},
				"Web": map[string]any{host: map[string]any{"Handlers": map[string]any{"/": map[string]any{"Proxy": target}}}}}
		}
		if len(foreground) > 0 {
			out["Foreground"] = foreground
		}
		reply(w, out)
	})
	mux.HandleFunc("/localapi/v0/funnel", guarded(func(w http.ResponseWriter, r *http.Request) {
		port, target := r.URL.Query().Get("port"), r.URL.Query().Get("target")
		var background struct{ TCP map[string]any }
		load("/run/tailscale/serve.json", &background)
		mu.Lock()
		_, busy := sessions[port]
		self, allowed := now.Devices[0], now.HTTPS && now.Funnel
		mu.Unlock()
		if !allowed {
			http.Error(w, "Funnel is not enabled on your tailnet", 403)
			return
		}
		if busy || background.TCP[port] != nil {
			http.Error(w, "foreground already exists under this port", 409)
			return
		}
		res, err := c.Get(control + "/cert/" + self.Name + "." + suffix)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer res.Body.Close()
		pair, _ := io.ReadAll(res.Body)
		cut := max(0, strings.Index(string(pair), "-----BEGIN CERTIFICATE"))
		cert, err := tls.X509KeyPair(pair[cut:], pair[:cut])
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		l, err := tls.Listen("tcp", net.JoinHostPort(self.IP, port), &tls.Config{Certificates: []tls.Certificate{cert}})
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		to, _ := url.Parse(target)
		public := &http.Server{Handler: httputil.NewSingleHostReverseProxy(to)}
		go func() { _ = public.Serve(l) }()
		mu.Lock()
		sessions[port] = target
		mu.Unlock()
		w.WriteHeader(200)
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
		public.Close()
		mu.Lock()
		delete(sessions, port)
		mu.Unlock()
	}))
	mux.HandleFunc("/localapi/v0/set", guarded(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		q := r.URL.Query()
		if q.Has("operator") {
			me.Operator = q.Get("operator")
		}
		if q.Has("up") {
			me.Up = q.Get("up") == "true"
		}
		err := save(file, me)
		mu.Unlock()
		if err == nil {
			err = sync()
		}
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		reply(w, true)
	}))
	_ = os.MkdirAll("/run/tailscale", 0o755)
	_ = os.Remove(socket)
	l, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	_ = os.Chmod(socket, 0o666)
	if c, err := net.Dial("unixgram", os.Getenv("NOTIFY_SOCKET")); err == nil { // for systemd: it can be used now
		_, _ = c.Write([]byte("READY=1"))
		c.Close()
	}
	return (&http.Server{Handler: mux, ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
		raw, err := conn.(*net.UnixConn).SyscallConn()
		if err != nil {
			return ctx
		}
		uid := uint32(65534)
		_ = raw.Control(func(fd uintptr) {
			if u, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED); err == nil {
				uid = u.Uid
			}
		})
		return context.WithValue(ctx, creds{}, uid)
	}}).Serve(l)
}

// magicDNS puts the names of the devices into /etc/hosts.
func magicDNS(devices []device) error {
	const mark = " # tailscale"
	old, err := os.ReadFile("/etc/hosts")
	if err != nil {
		return err
	}
	var b strings.Builder
	for line := range strings.Lines(string(old)) {
		if !strings.HasSuffix(strings.TrimSpace(line), mark) {
			b.WriteString(line)
		}
	}
	for _, d := range devices {
		for _, ip := range []string{d.IP, d.IP6} {
			fmt.Fprintf(&b, "%s %s.%s %s%s\n", ip, d.Name, suffix, d.Name, mark)
		}
	}
	if b.String() == string(old) {
		return nil
	}
	return os.WriteFile("/etc/hosts", []byte(b.String()), 0o644)
}

func tailscale(args []string) int {
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
	ask := func(path string) ([]byte, int) {
		res, err := c.Get("http://local-tailscaled.sock/localapi/v0/" + path)
		if err != nil {
			return []byte("failed to connect to local tailscaled; it doesn't appear to be running (sudo systemctl start tailscaled ?)"), 0
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return b, res.StatusCode
	}
	if len(args) == 0 {
		return fail("USAGE\n  tailscale [flags] <subcommand> [command flags]")
	}
	set := func(q url.Values) int {
		if b, code := ask("set?" + q.Encode()); code != 200 {
			return fail("%s\n\nUse 'sudo tailscale %s'.\nTo not require root, use 'sudo tailscale set --operator=$USER' once.", strings.TrimSpace(string(b)), strings.Join(args, " "))
		}
		return 0
	}
	flags := flag.NewFlagSet("tailscale "+args[0], flag.ExitOnError)
	operator, asJSON, port := flags.String("operator", "", ""), flags.Bool("json", false, ""), flags.String("https", "", "")
	_ = flags.Parse(args[1:])
	var status struct {
		BackendState string
		Self         struct{ TailscaleIPs []string }
	}
	switch args[0] {
	case "version", "--version":
		fmt.Println("1.106.6")
	case "status":
		b, code := ask("status")
		if code != 200 {
			return fail("%s", b)
		}
		if *asJSON {
			fmt.Printf("%s", b)
			return 0
		}
		_ = json.Unmarshal(b, &status)
		if status.BackendState != "Running" {
			fmt.Println("Logged out.")
			return 1
		}
		fmt.Println(status.Self.TailscaleIPs[0])
	case "ip":
		b, _ := ask("status")
		_ = json.Unmarshal(b, &status)
		if len(status.Self.TailscaleIPs) == 0 {
			return fail("no current Tailscale IPs; state: %s", status.BackendState)
		}
		fmt.Println(strings.Join(status.Self.TailscaleIPs, "\n"))
	case "up":
		if code := set(url.Values{"up": {"false"}}); code != 0 {
			return code
		}
		fmt.Fprint(os.Stderr, "\nTo authenticate, visit:\n\n\thttps://login.tailscale.com/a/standin\n\n")
		time.Sleep(time.Second)
		q := url.Values{"up": {"true"}}
		if slices.ContainsFunc(args, func(s string) bool { return strings.HasPrefix(s, "--operator") }) {
			q.Set("operator", *operator)
		}
		if code := set(q); code != 0 {
			return code
		}
		fmt.Fprintln(os.Stderr, "Success.")
	case "down":
		return set(url.Values{"up": {"false"}})
	case "set":
		return set(url.Values{"operator": {*operator}})
	case "serve": // only: serve status --json
		b, code := ask("serve")
		if code != 200 {
			return fail("%s", b)
		}
		fmt.Printf("%s", b)
	case "funnel": // only in the foreground
		res, err := c.Get("http://local-tailscaled.sock/localapi/v0/funnel?" + url.Values{"port": {*port}, "target": {flags.Arg(0)}}.Encode())
		if err != nil {
			return fail("%s", err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			b, _ := io.ReadAll(res.Body)
			return fail("%s", strings.TrimSpace(string(b)))
		}
		fmt.Println("Available on the internet:\n\nPress Ctrl+C to exit.")
		_, _ = io.Copy(io.Discard, res.Body)
	case "whois":
		b, code := ask("whois?addr=" + url.QueryEscape(flags.Arg(0)))
		if code != 200 {
			return fail("%s", strings.TrimSpace(string(b)))
		}
		fmt.Printf("%s", b)
	case "debug":
		b, code := ask("prefs")
		if code != 200 {
			return fail("%s", b)
		}
		fmt.Printf("%s", b)
	default:
		return fail("unknown subcommand: %s", args[0])
	}
	return 0
}
