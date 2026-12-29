package site

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
)

func containerized(s Site) bool                { return s.Kind == "stack" || s.Kind == "container" }
func envFile(n *node.Node, name string) string { return n.Data("sites", name, "env") }

var envKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func envNames(b []byte) ([]string, error) {
	names := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, _, ok := strings.Cut(line, "=")
		if !ok || !envKey.MatchString(k) {
			return nil, errors.New("use one NAME=value per line")
		}
		names[k] = true
	}
	return slices.Sorted(maps.Keys(names)), nil
}

func composeCommand(ctx context.Context, n *node.Node, args ...string) *exec.Cmd {
	cmd := docker.Command(ctx, n, append([]string{"compose"}, args...)...)
	// Do not pass the daemon's credentials or let its environment override site values.
	env := cmd.Environ()
	cmd.Env = []string{}
	for _, e := range env {
		k, _, _ := strings.Cut(e, "=")
		if slices.Contains([]string{"PATH", "HOME", "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "XDG_RUNTIME_DIR", "TMPDIR", "SSH_AUTH_SOCK"}, k) {
			cmd.Env = append(cmd.Env, e)
		}
	}
	return cmd
}

type logKey struct{}

var unescape = strings.NewReplacer(`\'`, `'`, `\"`, `"`, `\\`, `\`, `\$`, `$`)

func redact(n *node.Node, name, text string) string {
	for line := range strings.SplitSeq(string(fileBytes(envFile(n, name)))+"\n"+string(fileBytes(appFile(n, name))), "\n") {
		if _, raw, ok := strings.Cut(line, "="); ok {
			value, _, _ := strings.Cut(raw, " #")
			for _, v := range []string{raw, value} {
				if v = strings.Trim(v, " \"'\r"); v != "" {
					text = strings.ReplaceAll(text, v, "[hidden]")
					text = strings.ReplaceAll(text, unescape.Replace(v), "[hidden]") // as the app has it
				}
			}
		}
	}
	return notify.Redact(text)
}
func commandError(n *node.Node, name, action string, err error) error {
	var exit *exec.ExitError
	detail := err.Error()
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		detail = redact(n, name, string(exit.Stderr))
	}
	lines := strings.Split(strings.TrimSpace(detail), "\n")
	return fmt.Errorf("docker compose %s failed for %s. %s", action, name, strings.Join(lines[max(0, len(lines)-12):], "\n"))
}
func compose(ctx context.Context, n *node.Node, name string, d deployment, args ...string) (string, error) {
	base := []string{"-p", "lynk-" + name, "--env-file", envFile(n, name), "-f", d.File}
	for _, profile := range d.Profiles {
		base = append(base, "--profile", profile)
	}
	cmd := composeCommand(ctx, n, append(base, args...)...)
	log, _ := ctx.Value(logKey{}).(func(string))
	if log == nil || !slices.Contains([]string{"build", "up", "down"}, args[0]) {
		b, err := cmd.Output()
		if err != nil {
			return "", commandError(n, name, args[0], err)
		}
		return string(b), nil
	}
	r, w := io.Pipe()
	cmd.Stdout = w
	cmd.Stderr = w
	done := make(chan error, 1)
	go func() { err := cmd.Run(); w.Close(); done <- err }()
	defer r.Close()
	lines := bufio.NewScanner(r)
	lines.Buffer(nil, 1<<20)
	var tail []string
	for lines.Scan() {
		line := redact(n, name, lines.Text())
		tail = append(tail, line)
		tail = tail[max(0, len(tail)-20):]
		log(strings.Join(tail, "\n"))
	}
	if lines.Err() != nil {
		r.Close()
	}
	if err := <-done; err != nil {
		if len(tail) == 0 {
			return "", commandError(n, name, args[0], err)
		}
		return "", fmt.Errorf("docker compose %s failed for %s. %s", args[0], name, strings.Join(tail, "\n"))
	}
	return "", lines.Err()
}

func validFolder(v Folder) bool {
	return filepath.IsAbs(v.Host) && filepath.IsAbs(v.Inside) && filepath.Clean(v.Host) == v.Host && v.Host != "/" && !strings.ContainsAny(v.Host+v.Inside, "$:\n") && !strings.HasSuffix(v.Host, ".sock")
}

func safeMount(n *node.Node, path string) error {
	real := path
	for parent := path; parent != "/"; parent = filepath.Dir(parent) {
		if target, err := filepath.EvalSymlinks(parent); err == nil {
			real = filepath.Join(target, strings.TrimPrefix(path, parent))
			break
		}
	}
	for _, sensitive := range []string{"/var/lib/docker", "/private/var/lib/docker", filepath.Join(n.Home, ".t3"), filepath.Join(n.Home, ".claude"), filepath.Join(n.Home, ".codex"), filepath.Join(n.Home, ".local/share/docker"), "/proc", "/dev", "/sys", "/run", "/var/run", "/private/var/run", "/etc", "/private/etc", n.Config(), n.Data(), n.State(), filepath.Join(n.Home, ".docker"), filepath.Join(n.Home, ".ssh")} {
		if real == "/" || real == sensitive || strings.HasPrefix(real, sensitive+"/") || strings.HasPrefix(sensitive, real+"/") {
			return errors.New("use a dedicated data folder outside system and LYNK files")
		}
	}
	return nil
}

var serviceName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

func build(ctx context.Context, n *node.Node, s *Site, doc object, d *deployment) error {
	if err := docker.Ready(ctx, n); err != nil {
		return err
	}
	if _, err := os.Stat(envFile(n, s.Name)); errors.Is(err, os.ErrNotExist) {
		if err = node.WriteFile(envFile(n, s.Name), nil); err != nil {
			return err
		}
	}
	if err := writeAppEnv(n, *s); err != nil {
		return err
	}
	d.Profiles = webProfiles(doc, s.Service+"-"+d.Slot)
	if err := node.WriteJSON(d.File, doc); err != nil {
		return err
	}
	_, err := compose(ctx, n, s.Name, *d, "build")
	if err != nil {
		return err
	}
	return inspectImages(ctx, n, s, d, doc)
}
func up(ctx context.Context, n *node.Node, s Site, d *deployment) error {
	if err := mounted(s); err != nil {
		return err
	}
	return startSlot(ctx, n, s, d)
}
func down(ctx context.Context, n *node.Node, name string, d deployment) error {
	if d.File == "" {
		return nil
	}
	_, err := compose(context.WithoutCancel(ctx), n, name, d, "down")
	return err
}

func containers(ctx context.Context, n *node.Node, name string, d deployment) []Container {
	out, err := compose(ctx, n, name, d, "ps", "-a", "--format", "json")
	if err != nil {
		return nil
	}
	var result []Container
	dec := json.NewDecoder(strings.NewReader(out))
	for dec.More() {
		var row struct{ ID, Service, Image, State, Health, Ports string }
		if dec.Decode(&row) != nil {
			break
		}
		c := Container{Service: strings.TrimSuffix(row.Service, "-"+d.Slot), Image: row.Image, State: row.State, Health: row.Health, Ports: strings.Fields(row.Ports)}
		if row.State == "running" {
			usage, _ := docker.Output(ctx, n, "stats", "--no-stream", "--format", "{{.MemUsage}}", row.ID)
			var amount float64
			var unit string
			fmt.Fscanf(bytes.NewBufferString(usage), "%f%s", &amount, &unit)
			c.Memory = int64(amount * map[string]float64{"B": 1, "KiB": 1024, "MiB": 1 << 20, "GiB": 1 << 30}[unit])
		}
		result = append(result, c)
	}
	return result
}

func webProfiles(doc object, service string) []string {
	web := doc["services"].(object)[service].(object)
	profiles, _ := web["profiles"].([]any)
	var enabled []string
	for _, v := range profiles {
		if p, ok := v.(string); ok {
			enabled = append(enabled, p)
		}
	}
	return enabled
}
