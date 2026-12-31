package project

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/service"
)

type instance struct {
	Server
	ID        string
	PID       int
	Args, Env []string
	At        time.Time
}

var errAction = node.Fix("server_problem", "that server action failed", "lynk server list", false)
var protectedName = regexp.MustCompile(`(?i)(^|[./_-])(lynk|t3code|t3|docker|dbus|sshd)([./_-]|$)`)
var sensitive = regexp.MustCompile(`(?i)(token|secret|pass(word|wd)?|authorization|api[-_]?key|credentials?|bearer|private[-_]?key|cookie|signature|session|://[^/ ]+@|[a-z0-9+/=_-]{28,})`)
var pathInLog = regexp.MustCompile(`(?:^|[[:space:]])(?:\.{0,2}/)[a-zA-Z0-9._-]+(?:/[a-zA-Z0-9._-]+)+`)
var safeWord = regexp.MustCompile(`^([a-zA-Z0-9._/-]{1,60}|--?[a-zA-Z0-9-]+=[0-9]{1,5})$`)

func display(args []string) string {
	var out []string
	hide := false
	for i, a := range args {
		if i == 0 {
			a = filepath.Base(a)
		}
		secret := sensitive.MatchString(a)
		if hide || secret || !safeWord.MatchString(a) {
			out = append(out, "…")
		} else {
			out = append(out, a)
		}
		hide = secret || strings.HasPrefix(a, "-") && !strings.Contains(a, "=") && !slices.Contains([]string{"-p", "--port", "--host", "--config", "--filter"}, a)
	}
	return strings.Join(out, " ")
}

func protected(n *node.Node, s instance) bool {
	// The name of a simulator is free to choose: "lab-lynk" is not LYNK itself.
	named := s.Kind != "simulator" && (protectedName.MatchString(s.Name) || protectedName.MatchString(s.ID))
	if named || strings.HasPrefix(s.Name, "com.apple.") || within(n.Data(), s.Dir) || within(n.Config(), s.Dir) || within(n.State(), s.Dir) {
		return true
	}
	if len(s.Args) > 0 && protectedName.MatchString(filepath.Base(s.Args[0])) {
		return true
	}
	for _, w := range n.Me().Watch {
		if !w.Protected {
			continue
		}
		for _, pat := range w.Services {
			for _, name := range []string{s.ID, s.Name, s.Name + ".service"} {
				if match, _ := filepath.Match(pat, name); match {
					return true
				}
			}
		}
	}
	return false
}

func (s *instance) capabilities(n *node.Node, stopped bool) {
	s.Can = nil
	if protected(n, *s) {
		s.Note = "protected"
		return
	}
	if stopped {
		s.Can = []string{"start", "rm"}
		if s.Kind == "dev" && !missing(logPath(n, s.Server)) {
			s.Can = append(s.Can, "logs")
		}
		return
	}
	s.Can = []string{"stop"}
	if s.Kind == "container" || s.Kind == "service" || s.Kind == "dev" && !missing(logPath(n, s.Server)) {
		s.Can = append(s.Can, "logs")
	}
	if s.Kind == "dev" && s.Project != "" {
		s.Can = append(s.Can, "move")
	}
	if s.Kind == "simulator" && strings.Contains(s.Command, ".iOS-") { // see internal/simulator
		s.Can = append(s.Can, "open")
	}
}

func dockerOutput(ctx context.Context, n *node.Node, args ...string) string {
	cmd := dockerCmd(ctx, n, args...)
	if cmd == nil {
		return ""
	}
	b, _ := cmd.Output()
	return string(b)
}

func containers(ctx context.Context, n *node.Node) []instance {
	var out []instance
	ports := regexp.MustCompile(`:(\d+)->`)
	for line := range strings.SplitSeq(dockerOutput(ctx, n, "ps", "--no-trunc", "--format", `{{.ID}}\t{{.Names}}\t{{.Image}}\t{{.CreatedAt}}\t{{.Ports}}\t{{.Label "com.docker.compose.project"}}`), "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 6 {
			continue
		}
		s := instance{ID: f[0], Server: Server{Name: f[1], Command: display([]string{f[2]}), Kind: "container", Project: f[5]}}
		s.Since, _ = time.Parse("2006-01-02 15:04:05 -0700 MST", f[3])
		for _, m := range ports.FindAllStringSubmatch(f[4], -1) {
			p, _ := strconv.Atoi(m[1])
			s.Ports = append(s.Ports, p)
		}
		out = append(out, s)
	}
	return out
}

func discover(ctx context.Context, n *node.Node) []instance {
	if home, e := os.UserHomeDir(); e != nil || n.Home != home {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	ps := processes(ctx)
	dirs := workingDirs(ctx)
	byPID := units(ctx, ps)
	all := map[string]instance{}
	for _, w := range n.Me().Watch {
		matches, _ := service.Match(ctx, w.Services)
		for id, st := range matches {
			if st.Running {
				byPID[st.PID] = id
				all[id] = instance{ID: id, PID: st.PID, Server: Server{Kind: "service", Name: id, Command: id, Since: st.Since, Project: w.Project}}
			}
		}
	}
	android := map[int]bool{}
	for pid, x := range ps {
		if !strings.HasPrefix(x.name, "qemu-system-") && x.name != "emulator" {
			continue
		}
		args := arguments(pid, false)
		for i, a := range args {
			if a == "-avd" && i+1 < len(args) {
				android[pid] = true
				if strings.HasPrefix(args[i+1], "lynk-android-") { // package simulator tells about its own
					break
				}
				id := "avd-" + args[i+1]
				all[id] = instance{ID: id, PID: pid, Args: args, Server: Server{Name: args[i+1], Kind: "simulator", Dir: dirs[pid], Command: "Android emulator", Since: x.since, Memory: x.memory}}
				break
			}
		}
	}
	for pid, ports := range listeners(ctx) {
		x, ok := ps[pid]
		if !ok || ignored(x.name) || pid == os.Getpid() || android[pid] {
			continue
		}
		dir := dirs[pid]
		unit := byPID[pid]
		for i, parent := 0, x.parent; i < 12 && unit == "" && parent > 1; i, parent = i+1, ps[parent].parent {
			if ignored(ps[parent].name) {
				break
			}
			unit = byPID[parent]
		}
		if strings.HasPrefix(unit, "com.apple.CoreSimulator.") || strings.HasPrefix(unit, "lynk-android-") { // the simulator it runs in is listed
			continue
		}
		if unit == "" && (dir == "" || strings.HasPrefix(dir, "/System/") || strings.Contains(dir, "/.t3/runtime/")) {
			continue
		}
		key := unit
		if key == "" {
			pid = launcher(pid, ps, dirs)
			x = ps[pid]
			dir = dirs[pid]
			key = "pid-" + strconv.Itoa(pid)
		}
		s, known := all[key]
		if !known {
			s = instance{ID: key, PID: pid, Server: Server{Kind: "service", Name: key, Dir: dir, Since: x.since, Command: key}}
			if unit == "" {
				s.Kind = "dev"
				s.Args = restartArgs(arguments(pid, false))
				if len(s.Args) == 0 {
					continue
				}
				s.Command = display(s.Args)
				s.Name = x.name + "-" + strconv.Itoa(ports[0])
			}
			if p, ok := Of(ctx, n, dir); ok {
				s.Project = p.Name
				if unit == "" {
					s.Name = p.Name + "-" + strconv.Itoa(ports[0])
				}
			}
		}
		s.Memory += x.memory
		s.Ports = append(s.Ports, ports...)
		all[key] = s
	}
	out := append(containers(ctx, n), simulators(ctx)...)
	for _, s := range all {
		out = append(out, s)
	}
	for i := range out {
		s := &out[i]
		slices.Sort(s.Ports)
		s.Ports = slices.Compact(s.Ports)
		s.capabilities(n, false)
	}
	slices.SortFunc(out, func(a, b instance) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func history(n *node.Node) ([]instance, error) {
	var out []instance
	b, e := os.ReadFile(n.State("servers.json"))
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil || json.Unmarshal(b, &out) != nil {
		return nil, errors.New("cannot read stopped servers")
	}
	out = slices.DeleteFunc(out, func(x instance) bool { return time.Since(x.At) > 14*24*time.Hour })
	for i := range out {
		out[i].capabilities(n, true)
	}
	return out, nil
}

func public(running, stopped []instance) Servers {
	s := Servers{}
	for _, x := range running {
		s.Running = append(s.Running, x.Server)
	}
	for _, x := range stopped {
		s.Stopped = append(s.Stopped, x.Server)
	}
	return s
}

func pick(xs []instance, name string) (instance, error) {
	var found []instance
	port, _ := strconv.Atoi(name)
	for _, s := range xs {
		if name == s.Name || name == s.ID || port != 0 && slices.Contains(s.Ports, port) {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		return instance{}, node.Fix("server_missing", "choose one server by name or port", "lynk server list", false)
	}
	return found[0], nil
}

func logPath(n *node.Node, s Server) string {
	return n.State("logs", digest([]byte(s.Name+"\x00"+s.Dir))+".log")
}

// Keep the filter alive when the short-lived CLI exits. Raw program output
// goes through a pipe and never to the log file.
func filterLogs(c *cli.Ctx) error {
	var known []string
	if p, root, e := here(c, c.Node, c.Dir); e == nil {
		for _, f := range envFiles(c, p, root, book{}) {
			s, _, e := readPrivate(c, root, f)
			if e != nil {
				continue
			}
			m, _ := values(s)
			for _, raw := range m {
				for line := range strings.SplitSeq(value(raw), "\n") {
					if redactValue(line) {
						known = append(known, line)
					}
				}
			}
		}
	}
	reader := bufio.NewReaderSize(c.In, 64<<10)
	for {
		line, more, e := reader.ReadLine()
		if e != nil {
			if e == io.EOF {
				return nil
			}
			return e
		}
		line = ansi.ReplaceAll(line, nil)
		hide := more || sensitive.Match(pathInLog.ReplaceAll(line, nil)) || logAssignment.Match(line) || strings.ContainsRune(string(line), '\x1b')
		text := string(line)
		for _, v := range known {
			if strings.Contains(text, v) {
				hide = true
				break
			}
		}
		for more {
			_, more, _ = reader.ReadLine()
		}
		if hide {
			c.Say("[hidden]")
		} else {
			c.Say("%s", line)
		}
	}
}

func launch(ctx context.Context, n *node.Node, s instance) error {
	if len(s.Args) == 0 {
		return errAction
	}
	// A port that was already listening cannot prove this launch succeeded.
	ports := slices.DeleteFunc(slices.Clone(s.Ports), answers)
	if len(s.Ports) > 0 && len(ports) == 0 {
		return errors.New("the server ports are already in use")
	}
	path := logPath(n, s.Server)
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	f, e := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	args := scopeArgs(s.Args)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = s.Dir
	reader, writer, e := os.Pipe()
	if e != nil {
		return e
	}
	defer reader.Close()
	filterArgs := scopeArgs([]string{node.Program(), "server", "record"})
	filter := exec.Command(filterArgs[0], filterArgs[1:]...)
	filter.Dir = s.Dir
	filter.Env = n.Env()
	filter.Stdin = reader
	filter.Stdout = f
	filter.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if filter.Start() != nil {
		writer.Close()
		return errAction
	}
	go filter.Wait()
	cmd.Stdout = writer
	cmd.Stderr = writer
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Env = append(os.Environ(), s.Env...)
	e = cmd.Start()
	writer.Close()
	if e != nil {
		return errAction
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	deadline := time.After(90 * time.Second)
	for {
		ok := len(ports) == 0
		for _, port := range ports {
			ok = ok || answers(port)
		}
		if ok {
			return nil
		}
		select {
		case <-done:
			return errAction
		case <-ctx.Done():
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			return ctx.Err()
		case <-deadline:
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			return errAction
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func answers(port int) bool {
	for _, host := range []string{"127.0.0.1", "::1"} {
		c, e := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 200*time.Millisecond)
		if e == nil {
			c.Close()
			return true
		}
	}
	return false
}

func action(ctx context.Context, n *node.Node, s instance, verb string) error {
	if protected(n, s) {
		return errors.New("this server is protected")
	}
	switch s.Kind {
	case "dev", "simulator":
		if s.Kind == "simulator" && !strings.HasPrefix(s.ID, "avd-") {
			return simulator(ctx, s.ID, verb)
		}
		if verb == "start" {
			return launch(ctx, n, s)
		}
		ps := processes(ctx)
		current, ok := ps[s.PID]
		if !ok || !current.since.Equal(s.Since) || !slices.Equal(restartArgs(arguments(s.PID, false)), s.Args) || s.PID < 2 {
			return errAction
		}
		return stopTree(ctx, s.PID, ps)
	case "container":
		cmd := dockerCmd(ctx, n, verb, s.ID)
		if cmd != nil && cmd.Run() == nil {
			return nil
		}
	case "service":
		if verb == "start" {
			if len(s.Args) > 0 && runtime.GOOS == "linux" {
				state, e := service.Look(ctx, s.ID)
				if e != nil {
					return e
				}
				if !state.Exists {
					return startTransient(ctx, s)
				}
			}
			return service.Start(ctx, s.ID)
		}
		return service.Stop(ctx, s.ID)
	}
	return errAction
}

func logs(c *cli.Ctx, s instance) error {
	var data string
	switch s.Kind {
	case "service":
		b, e := service.Logs(c, s.ID, 100)
		if e != nil {
			return errAction
		}
		data = b
	case "container":
		cmd := dockerCmd(c, c.Node, "logs", "--tail", "100", s.ID)
		if cmd == nil {
			return errAction
		}
		b, e := cmd.CombinedOutput()
		if e != nil {
			return errAction
		}
		data = string(b)
	case "dev":
		f, e := os.Open(logPath(c.Node, s.Server))
		if e != nil {
			return errAction
		}
		defer f.Close()
		_, _ = f.Seek(-65536, io.SeekEnd)
		b, _ := io.ReadAll(io.LimitReader(f, 65536))
		data = string(b)
	}
	copy := *c
	copy.In = strings.NewReader(data)
	copy.Dir = s.Dir
	return filterLogs(&copy)
}

func serverCommand(operation string) func(*cli.Ctx) error {
	return func(c *cli.Ctx) error {
		verb := operation
		n := c.Node
		done, e := lock(c, n, "servers")
		if e != nil {
			return e
		}
		defer done()
		stopped, e := history(n)
		if e != nil {
			return e
		}
		running := discover(c, n)
		if verb == "list" {
			all := map[string]Servers{n.Name: public(running, stopped)}
			looks, _ := n.Looks(c)
			for m, l := range looks {
				if m == n.Name {
					continue
				}
				if l.Away {
					c.Say("%s is away", m)
				}
				var s Servers
				if l.Part("servers", &s) {
					all[m] = s
				}
			}
			c.Set("servers", all)
			for m, x := range all {
				for _, s := range x.Running {
					c.Say("%s  %s  %s  %v  %s", m, s.Name, s.Kind, s.Ports, s.Note)
				}
				for _, s := range x.Stopped {
					c.Say("%s  %s  stopped", m, s.Name)
				}
			}
			return nil
		}
		xs := running
		if verb == "start" || verb == "rm" {
			xs = stopped
		} else if verb == "show" || verb == "logs" {
			xs = append(xs, stopped...)
		}
		s, e := pick(xs, c.Text("name"))
		if e != nil {
			if verb == "start" {
				if p, root, err := here(c, n, c.Dir); err == nil {
					if app, ok := p.Apps[c.Text("name")]; ok {
						return buildApp(c, root, app)
					}
				}
			}
			return e
		}
		c.Set("server", s.Server)
		if verb == "show" {
			c.Say("%s  %s  %s  %v  %s  %s", s.Name, s.Command, s.Dir, s.Ports, s.Note, strings.Join(s.Can, ", "))
			return nil
		}
		if !slices.Contains(s.Can, verb) {
			return errors.New("this server does not allow that action")
		}
		if verb == "logs" {
			return logs(c, s)
		}
		if s.Kind == "service" && verb == "stop" && runtime.GOOS == "linux" {
			if err := rememberTransient(c, &s); err != nil {
				return err
			}
			if protected(n, s) {
				return errAction
			}
		}
		keepEnv(&s)
		if verb == "move" {
			if e = move(c, s); e != nil {
				return e
			}
			if c.Has("--copy") {
				return nil
			}
			verb = "stop"
		}
		if e = apply(c, n, s, verb, stopped); e == nil {
			c.Say("%s  %s", verb, s.Name)
		}
		return e
	}
}

// keepEnv remembers the few settings a stopped server needs to start again.
func keepEnv(s *instance) {
	if s.Kind != "dev" && (s.Kind != "service" || len(s.Args) == 0) || !s.At.IsZero() {
		return
	}
	for _, kv := range arguments(s.PID, true) {
		k, _, _ := strings.Cut(kv, "=")
		if slices.Contains([]string{"PORT", "HOST", "NODE_ENV", "BIND_ADDR", "BROWSER"}, k) {
			s.Env = append(s.Env, kv)
		}
	}
}

// apply starts, stops or forgets a server and keeps the list of stopped ones. The caller holds the lock.
func apply(ctx context.Context, n *node.Node, s instance, verb string, stopped []instance) error {
	path := n.State("servers.json")
	prior := slices.Clone(stopped)
	stopped = slices.DeleteFunc(stopped, func(x instance) bool { return x.Name == s.Name && x.Dir == s.Dir })
	if verb == "stop" {
		s.At = time.Now()
		stopped = append(stopped, s)
		if e := node.WriteJSON(path, stopped); e != nil {
			return e
		}
	}
	if verb != "rm" {
		if e := action(ctx, n, s, verb); e != nil {
			if verb == "stop" {
				_ = node.WriteJSON(path, prior)
			}
			return e
		}
	}
	return node.WriteJSON(path, stopped)
}

func registerServers(d *node.Daemon) {
	d.Every("servers", 10*time.Second, func(ctx context.Context) error {
		if len(d.Settings().Names("machines")) == 0 {
			return nil
		}
		stopped, e := history(d.Node)
		if e != nil {
			return e
		}
		return d.Tell("servers", public(discover(ctx, d.Node), stopped))
	})
	d.Every("idle", 5*time.Minute, func(ctx context.Context) error {
		_, e := idleTrees(ctx, d.Node, discover(ctx, d.Node), time.Now())
		return e
	})
	d.Mux.HandleFunc("POST /server/move", func(w http.ResponseWriter, r *http.Request) {
		if e := receive(r.Context(), d.Node, r.Body); e != nil {
			node.Reject(w, e, 400)
			return
		}
		node.Reply(w, true)
	})
}

func buildApp(c *cli.Ctx, root string, app App) error {
	if app.ID == "" || app.Build == "" || app.Dir != "" && app.Dir != "." && !relative(app.Dir) {
		return errors.New("set the app id, build command and folder in the project settings")
	}
	cmd := exec.CommandContext(c, "sh", "-ec", app.Build)
	cmd.Dir = filepath.Join(root, app.Dir)
	cmd.Env = append(os.Environ(), "CHECKOUT="+root, "APP_ID="+app.ID, "APP_SCHEME="+app.Scheme, "PATH="+c.Node.Data("own", "bin")+":"+os.Getenv("PATH"))
	if cmd.Run() != nil {
		return errors.New("the native build failed. Check the project's app settings")
	}
	c.Say("Built %s", app.ID)
	return nil
}

func scopeArgs(args []string) []string {
	if runtime.GOOS == "linux" && os.Getenv("INVOCATION_ID") != "" {
		return append([]string{"systemd-run", "--user", "--scope", "--quiet", "--"}, args...)
	}
	return args
}

func rememberTransient(ctx context.Context, s *instance) error {
	if strings.TrimSpace(output(ctx, "systemctl", "--user", "show", "--value", "-p", "Transient", s.ID)) != "yes" {
		return nil
	}
	state, e := service.Look(ctx, s.ID)
	if e != nil || state.PID < 2 {
		return errAction
	}
	s.PID = state.PID
	s.Args = restartArgs(arguments(s.PID, false))
	s.Dir = workingDirs(ctx)[s.PID]
	if len(s.Args) == 0 || s.Dir == "" {
		return errors.New("could not save the transient service command. Left it running")
	}
	return nil
}

func startTransient(ctx context.Context, s instance) error {
	args := []string{"--user", "--unit=" + s.ID, "--working-directory=" + s.Dir}
	for _, kv := range s.Env {
		k, _, _ := strings.Cut(kv, "=")
		args = append(args, "--setenv="+k)
	}
	cmd := exec.CommandContext(ctx, "systemd-run", append(append(args, "--"), s.Args...)...)
	cmd.Env = append(os.Environ(), s.Env...)
	if cmd.Run() != nil {
		return errAction
	}
	return nil
}

func stopTree(ctx context.Context, pid int, ps map[int]process) error {
	ids := []int{pid}
	for i := 0; i < len(ids); i++ {
		for child, p := range ps {
			if p.parent == ids[i] && child > 1 {
				ids = append(ids, child)
			}
		}
	}
	if slices.Contains(ids, os.Getpid()) {
		return errAction
	}
	for _, id := range ids {
		if e := syscall.Kill(id, syscall.SIGTERM); e != nil && e != syscall.ESRCH {
			return errAction
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return node.Fix("server_problem", "could not confirm the server stopped", "lynk server list", false)
		case <-time.After(100 * time.Millisecond):
			current := processes(ctx)
			if len(current) == 0 {
				continue
			}
			alive := false
			for _, id := range ids {
				if p, ok := current[id]; ok && p.since.Equal(ps[id].since) {
					alive = true
					break
				}
			}
			if !alive {
				return nil
			}
		}
	}
}
