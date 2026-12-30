package site

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/service"
)

// devServer is saved on the site host as sites/NAME/server.json when LYNK manages a proxy site's dev server.
type devServer struct {
	Unit    string            `json:"unit"`
	Dir     string            `json:"dir"`
	Command string            `json:"command"`
	Env     map[string]string `json:"env,omitempty"`
}

// portOwner describes what listens on a local port so publish can catch processes that die with a session.
type portOwner struct {
	PID       int
	Unit      string
	Ephemeral bool // guaranteed to stop when the session ends (for example a T3 Code agent scope)
	Session   bool // running in an interactive session rather than a managed service or container
}

var (
	portInspector = inspectPort
	restartUnit   = service.Restart
	unitLogs      = service.Logs
)

func siteUnit(name string) string { return "lynk-site-" + name }

func sameSiteUnit(unit, siteName string) bool {
	want := siteUnit(siteName)
	return unit == want || unit == want+".service"
}

var (
	localServerEnvKeys    = []string{"PATH", "HOME", "LANG", "LC_ALL", "TERM", "TMPDIR", "XDG_RUNTIME_DIR", "PNPM_HOME", "NVM_DIR", "VOLTA_HOME", "BUN_INSTALL", "GOPATH", "CARGO_HOME", "RUSTUP_HOME", "VIRTUAL_ENV"}
	portableServerEnvKeys = []string{"PORT", "HOST", "NODE_ENV", "BIND_ADDR", "BROWSER"}
)

// safeServerEnv copies only non-secret runtime variables so unit files never hold credentials.
func safeServerEnv(local bool) map[string]string {
	out := map[string]string{}
	keys := portableServerEnvKeys
	if local {
		keys = append(append([]string{}, localServerEnvKeys...), portableServerEnvKeys...)
	}
	for _, k := range keys {
		v, ok := os.LookupEnv(k)
		if !ok || v == "" || strings.ContainsAny(v, "\r\n") || notify.CheckSecret(k, k+"="+v) != nil {
			continue
		}
		out[k] = v
	}
	return out
}

func (d devServer) serviceUnit(j *job) service.Unit {
	env := maps.Clone(d.Env)
	if env == nil {
		env = map[string]string{}
	}
	for _, k := range localServerEnvKeys {
		if env[k] != "" {
			continue
		}
		if v, ok := os.LookupEnv(k); ok && v != "" && !strings.ContainsAny(v, "\r\n") && notify.CheckSecret(k, k+"="+v) == nil {
			env[k] = v
		}
	}
	return service.Unit{
		Name:  d.Unit,
		About: "LYNK site " + j.name,
		Argv:  []string{"/bin/sh", "-c", d.Command},
		Dir:   d.Dir,
		Env:   env,
		Log:   j.path("server.log"),
		Group: true,
	}
}

func checkPortSession(ctx context.Context, name string, port int) (string, error) {
	owner, ok := portInspector(ctx, port)
	if !ok || sameSiteUnit(owner.Unit, name) {
		return "", nil
	}
	cmd := fmt.Sprintf("lynk site publish %s %d -- COMMAND", name, port)
	if owner.Ephemeral {
		where := cmp.Or(owner.Unit, "an agent session")
		return "", &cli.Problem{
			Code: "site_ephemeral",
			Text: fmt.Sprintf("port %d is running inside %s and will stop when this session ends. Stop it and publish with: %s", port, where, cmd),
			Next: []cli.Next{{Command: cmd, Why: "Start the dev server under LYNK so it keeps running until the site stops"}},
		}
	}
	if owner.Session {
		where := cmp.Or(owner.Unit, "a session")
		return fmt.Sprintf("Port %d is running in %s and is not managed by LYNK. If that session ends, this site will stop answering. To keep it running until the site stops, stop it and run: %s", port, where, cmd), nil
	}
	return "", nil
}

func portBusy(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func ipv6Only(port int) bool {
	if port <= 0 {
		return false
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort("::1", strconv.Itoa(port)), 200*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func dialHint(port int, err error) error {
	if err == nil || !strings.HasPrefix(err.Error(), "the app did not answer on ") {
		return err
	}
	if ipv6Only(port) {
		return fmt.Errorf("%w (the app listens on ::1 only, not 127.0.0.1. Bind 127.0.0.1, such as --host 127.0.0.1)", err)
	}
	return err
}

func proxyPort(s Site) int {
	_, p, err := net.SplitHostPort(s.To)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(p)
	return n
}

func (j *job) savedServer() (devServer, bool) {
	var srv devServer
	if read(j.path("server.json"), &srv) != nil || srv.Unit == "" || srv.Command == "" {
		return devServer{}, false
	}
	return srv, true
}

func (j *job) managedUnit() string {
	if j.live.Unit != "" {
		return j.live.Unit
	}
	if srv, ok := j.savedServer(); ok {
		return srv.Unit
	}
	return ""
}

func (j *job) serverTail(ctx context.Context, unit string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	text, _ := unitLogs(ctx, unit, 40)
	text = redact(j.Node, j.name, text)
	return text[max(0, len(text)-8192):]
}

func (j *job) explainDown(ctx context.Context, s Site, err error) error {
	if err == nil {
		return nil
	}
	unit := j.managedUnit()
	if unit == "" || s.Kind != "proxy" {
		return err
	}
	st, e := lookUnit(ctx, unit)
	if e != nil {
		return err
	}
	if !st.Exists {
		return fmt.Errorf("%w (service %s is not installed)", err, unit)
	}
	if !st.Running {
		why := cmp.Or(st.Why, "stopped")
		return fmt.Errorf("%w (service %s stopped: %s)", err, unit, why)
	}
	return err
}

func (j *job) startServer(ctx context.Context, s Site, old deployment, srv devServer, prev devServer, hadPrev, restart bool) (bool, error) {
	if srv.Unit == "" {
		srv.Unit = siteUnit(j.name)
	}
	if srv.Unit != siteUnit(j.name) {
		return false, errors.New("invalid dev server unit")
	}
	if strings.TrimSpace(srv.Command) == "" {
		return false, errors.New("give a command after --")
	}
	if err := notify.CheckSecret("command", srv.Command); err != nil {
		return false, err
	}
	info, err := os.Stat(srv.Dir)
	if err != nil || !info.IsDir() {
		return false, fmt.Errorf("working folder %s does not exist on %s", srv.Dir, j.Name)
	}
	port := proxyPort(s)
	owner, hasOwner := portInspector(ctx, port)
	ownedByUs := hasOwner && sameSiteUnit(owner.Unit, j.name)
	var wasRunning bool
	if st, e := lookUnit(ctx, srv.Unit); e == nil && st.Running {
		wasRunning = true
		if hadPrev && old.Unit == srv.Unit && old.Target == "http://"+s.To && (!hasOwner || owner.Unit == "") {
			ownedByUs = true
		}
	}
	if port > 0 && portBusy(s.To) && !ownedByUs {
		return false, fmt.Errorf("port %d is already in use. Stop what listens there or publish %d without -- COMMAND", port, port)
	}
	u := srv.serviceUnit(j)
	if err := install(ctx, u); err != nil {
		return true, err
	}
	if restart && wasRunning && hadPrev && reflect.DeepEqual(prev, srv) {
		if err := restartUnit(ctx, srv.Unit); err != nil {
			return true, err
		}
	}
	return true, nil
}
