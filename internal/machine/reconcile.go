package machine

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/service"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/t3"
)

func networkID(key string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(key))) }

func archiveNetwork(ctx context.Context, n *node.Node) (string, error) {
	if n.IsHub() && len(n.Settings().Machines()) > 1 {
		return "", node.Fix("move_hub", "move the hub first", "lynk admin hub MACHINE", true)
	}
	for _, name := range []string{"lynk", "lynk-gateway"} {
		s, e := service.Look(ctx, name)
		if e != nil {
			return "", e
		}
		if s.Exists {
			if e = service.Stop(ctx, name); e != nil {
				return "", e
			}
		}
	}
	if err := service.Remove(ctx, "lynk-tunnel"); err != nil {
		return "", err
	}
	base := filepath.Dir(n.Data())
	dir, e := os.MkdirTemp(base, "old-hub-"+time.Now().Format("20060102")+"-")
	if e != nil {
		return "", e
	}
	moved := map[string]string{}
	for key, p := range map[string]string{"config": n.Config(), "data": n.Data(), "state": n.State()} {
		to := filepath.Join(dir, key)
		if e = os.Rename(p, to); os.IsNotExist(e) {
			continue
		} else if e != nil {
			for from, to := range moved {
				_ = os.Rename(to, from)
			}
			return "", e
		}
		moved[p] = to
	}
	return dir, nil
}
func reconcile(ctx context.Context, n *node.Node, s tailStatus, environment string) error {
	m := n.Me()
	live := s.machine(n.Name)
	if !s.ready() || live.Host == "" || m.TailID != live.TailID {
		return nil
	}
	if live.Host == m.Host && live.Address == m.Address && (environment == "" || environment == m.T3) {
		return nil
	}
	_, e := n.Save(ctx, n.Name, "Refresh device details", func(f settings.Files) (map[string]string, error) {
		old, e := f.Machine(n.Name)
		if e != nil || old.TailID != live.TailID {
			return nil, e
		}
		old.Host, old.Address = live.Host, live.Address
		if environment != "" {
			old.T3 = environment
		}
		return map[string]string{"machines/" + n.Name + ".yaml": settings.Encode(old)}, nil
	})
	return e
}

var repairWait = 15 * time.Second
var versionPoll = 200 * time.Millisecond

func checkVersions(ctx context.Context, n *node.Node, l *checklist, fix bool) {
	limit := 3 * time.Second
	if fix { // the repair before this may have restarted it just now
		limit = repairWait
	}
	short, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var look node.Look
	for n.JSON(short, n.Name, http.MethodGet, "/look", nil, &look) != nil {
		select {
		case <-short.Done():
			return
		case <-time.After(versionPoll):
			if !fix {
				return
			}
		}
	}
	data, _ := os.ReadFile(n.State("gateway-version"))
	mismatch := look.Version != node.Version || string(data) != node.Version
	if mismatch && fix {
		mismatch = restart(n, node.Program()) != nil
	}
	l.add("running version", !mismatch, "restart both services with lynk machine doctor --fix", true)
}
func setupTools(ctx context.Context, n *node.Node, status t3.Status, fix bool, l *checklist) {
	if !status.Running {
		return
	}
	p := n.State("artifact-tools")
	b, _ := os.ReadFile(p)
	ok := string(b) == node.Program()
	if !ok && fix && t3.AddTools(ctx, n, "lynk", []string{node.Program(), "admin", "mcp"}) == nil {
		ok = node.WriteFile(p, []byte(node.Program())) == nil
	}
	l.add("artifact tools", ok, "run lynk machine doctor --fix with T3 open", true)
}
