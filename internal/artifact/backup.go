package artifact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/service"
	"github.com/getlynk/lynk/internal/settings"
)

var backupCommand = cli.Command{Noun: "admin", Verb: "backup", Summary: "make and check a second copy of the hub", Args: []cli.Arg{
	cli.Option("--to", "MACHINE", "keep the copies here"), cli.Yes("--status", "only show the last check"), cli.Yes("--accept", "accept the held history after review"),
}, Run: backup}
var recoverCommand = cli.Command{Noun: "admin", Verb: "recover", Summary: "restore a new hub from the last checked copy", Args: []cli.Arg{cli.Option("--from", "MACHINE", "restore from this backup machine"), cli.Yes("--force", "recover even if the old hub answers")}, Run: recoverHub}

// BackupStatus is the backup part of a machine report.
type BackupStatus = backupStatus

type backupStatus struct {
	Machine  string    `json:"machine"`
	Failures int       `json:"failures,omitempty"`
	Retry    time.Time `json:"retry,omitempty"`
	Last     string    `json:"last,omitempty"`
	Drill    time.Time `json:"drill"`
	Problem  string    `json:"problem,omitempty"`
}

func (b backupStatus) LastCopy() time.Time { at, _ := time.Parse(stamp, b.Last); return at }

func placement(ctx context.Context, n *node.Node, to string) (string, error) {
	network := n.Settings().Network()
	if to == "" && network.Backup != "" && network.Backup != network.Hub {
		if _, err := n.Find(network.Backup); err == nil {
			return network.Backup, nil
		}
	}
	if len(n.Settings().Machines()) < 2 {
		hub, _ := n.Settings().Machine(network.Hub)
		return "", errors.New("a backup needs a second machine. On another computer run: " + machine.Installer(hub.Host))
	}
	choice, e := machine.Place(ctx, n, machine.Need{Group: "backup", Not: []string{network.Hub}, Only: to})
	if e != nil {
		return "", e
	}
	target := choice.Machine
	if target == "" || target == network.Hub {
		return "", errors.New("a second machine is needed for backup")
	}
	_, e = n.Save(ctx, n.Name, "Keep backups on "+target, func(f settings.Files) (map[string]string, error) {
		current := f.Network()
		if current.Backup == target {
			return nil, nil
		}
		if current.Hub != network.Hub || current.Backup != network.Backup {
			return nil, errors.New("backup placement changed. Try again")
		}
		current.Backup = target
		return map[string]string{"network.yaml": settings.Encode(current)}, nil
	})
	return target, e
}
func backup(c *cli.Ctx) error {
	n := c.Node
	to := n.Settings().Network().Backup
	if !c.Has("--status") {
		var err error
		to, err = placement(c, n, c.Text("--to"))
		if err != nil {
			return err
		}
	}
	if to == "" {
		return cli.Fix("hub_backup_missing", "no backup machine yet", "lynk admin backup", false)
	}
	method := "POST"
	if c.Has("--status") {
		method = "GET"
	}
	var state backupStatus
	if err := n.JSON(c, to, method, "/backup", fields{"accept": c.Has("--accept")}, &state); err != nil {
		return err
	}
	result(c, state)
	c.Say("%s  last copy %s  restore drill %s", to, state.Last, state.Drill.Format(time.RFC3339))
	if state.Problem != "" {
		c.Say("%s", state.Problem)
		c.Attention()
	}
	return nil
}

func backupService(d *node.Daemon, s *store.Store) {
	if err := cleanUp(d.Node, true); err != nil {
		d.Log.Error("clean backups", "error", err)
	}
	serveCopies(d, s)
	moves(d, s)
	var mu sync.Mutex
	status := backupStatus{Machine: d.Name, Last: latest(d.Node)}
	if b, e := os.ReadFile(d.Data("backup.json")); e == nil {
		json.Unmarshal(b, &status)
		status.Last = latest(d.Node)
	}
	run := func(ctx context.Context, accept bool) error {
		if d.IsHub() {
			return errors.New("the hub cannot hold its own backup")
		}
		err := takeBackup(ctx, d.Node, &status, accept)
		status.Problem = ""
		if err != nil {
			status.Problem = err.Error()
			status.Failures = min(7, status.Failures+1)
			status.Retry = time.Now().Add(min(time.Hour, time.Minute<<status.Failures))
		} else {
			status.Failures = 0
			status.Retry = time.Time{}
		}
		return errors.Join(err, node.WriteJSON(d.Data("backup.json"), status), d.Tell("backup", status))
	}
	d.Mux.HandleFunc("/backup", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case "POST":
			var in struct{ Accept bool }
			if json.NewDecoder(r.Body).Decode(&in) != nil || d.IsHub() {
				http.Error(w, "use another machine", 400)
				return
			}
			_ = run(r.Context(), in.Accept)
		case "GET":
		default:
			http.Error(w, "use GET or POST", 405)
			return
		}
		node.Reply(w, status)
	})
	d.Every("backup retention", 24*time.Hour, func(ctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if err := cleanUp(d.Node, false); err != nil {
			return err
		}
		if err := thin(d.Data("backups"), time.Now()); !os.IsNotExist(err) {
			return err
		}
		return nil
	})
	if d.IsHub() {
		d.Every("backup alarm", time.Minute, func(ctx context.Context) error { return backupAlarm(ctx, d) })
		d.Every("backup placement", time.Minute, func(ctx context.Context) error {
			if len(d.Settings().Machines()) < 2 {
				return nil // setup says that a second one is missing
			}
			_, err := placement(ctx, d.Node, "")
			return err
		})
		return
	}
	d.Every("backup", time.Minute, func(ctx context.Context) error {
		if d.Settings().Network().Backup != d.Name {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		if t, e := time.Parse(stamp, status.Last); time.Now().Before(status.Retry) || e == nil && time.Since(t) < 15*time.Minute {
			return d.Tell("backup", status)
		}
		return run(ctx, false)
	})
}
func takeBackup(ctx context.Context, n *node.Node, status *backupStatus, accept bool) error {
	base := n.Data("backups")
	if err := os.MkdirAll(base, 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(base, ".part-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	prev := ""
	if name := latest(n); name != "" {
		prev = filepath.Join(base, name)
	}
	x := client{ctx, n}
	snap, err := x.pull(n.Settings().Network().Hub, "live", stage, prev)
	if err != nil {
		return err
	}
	held := filepath.Join(base, "held")
	if accept {
		candidate, e := saved(held)
		if e != nil {
			return errors.New("no held copy to accept")
		}
		if e := compare(ctx, held, prev, &candidate, true); e != nil {
			return e
		}
		if e := node.WriteJSON(filepath.Join(held, "copy.json"), candidate); e != nil {
			return e
		}
		prev = held
	}
	if err := compare(ctx, stage, prev, &snap, false); err != nil {
		if !accept {
			if e := node.WriteJSON(filepath.Join(stage, "copy.json"), snap); e != nil {
				return e
			}
			if e := os.RemoveAll(held); e != nil {
				return e
			}
			if e := os.Rename(stage, held); e != nil {
				return e
			}
		}
		return err
	}
	if err := node.WriteJSON(filepath.Join(stage, "copy.json"), snap); err != nil {
		return err
	}
	if time.Since(status.Drill) >= 7*24*time.Hour {
		drill, e := os.MkdirTemp(base, ".drill-")
		if e != nil {
			return e
		}
		defer os.RemoveAll(drill)
		if e := rehearse(ctx, stage, drill, snap); e != nil {
			return e
		}
		status.Drill = time.Now().UTC()
	}
	if err := keep(stage, base, snap); err != nil {
		return err
	}
	status.Last = snap.At
	if err := os.RemoveAll(held); err != nil {
		return err
	}
	return thin(base, time.Now())
}
func keep(stage, base string, snap snapshot) error {
	for _, repo := range repos { // the bundles have the same
		if err := os.RemoveAll(filepath.Join(stage, repo)); err != nil {
			return err
		}
	}
	return os.Rename(stage, filepath.Join(base, snap.At))
}

// keepOwn makes a checked copy of this hub on itself. The objects are hard links.
func keepOwn(ctx context.Context, n *node.Node) (string, error) {
	base := n.Data("backups")
	if err := os.MkdirAll(base, 0700); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(base, ".part-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	snap, err := client{ctx, n}.pull(n.Name, "live", stage, n.Data())
	if err != nil {
		return "", err
	}
	if err := compare(ctx, stage, "", &snap, false); err != nil {
		return "", err
	}
	if err := node.WriteJSON(filepath.Join(stage, "copy.json"), snap); err != nil {
		return "", err
	}
	return filepath.Join(base, snap.At), keep(stage, base, snap)
}
func rehearse(ctx context.Context, from, to string, snap snapshot) error {
	for _, part := range parts {
		if snap.Digests[part] == "" {
			continue
		}
		src, dst := copyFile(from, part), copyFile(to, part)
		sum, err := digest(src, false)
		if err != nil || sum != snap.Digests[part] {
			return errors.New("damaged " + part + " backup")
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			return err
		}
		if err := os.Link(src, dst); err != nil {
			return err
		}
	}
	if err := unpackRepos(ctx, to, snap); err != nil {
		return err
	}
	return store.InspectCopy(ctx, filepath.Join(to, "artifacts"), func(_, _, dest string) error {
		rel, _ := filepath.Rel(to, dest)
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return err
		}
		return os.Link(filepath.Join(from, rel), dest)
	})
}

// newestCopy asks every machine, because an earlier backup machine can have the only copy.
func newestCopy(ctx context.Context, n *node.Node, only string) (from, rev string, err error) {
	names := n.Settings().Names("machines")
	if only != "" {
		if _, err := n.Settings().Machine(only); err != nil {
			return "", "", err
		}
		names = []string{only}
	}
	var silent []string
	for _, name := range names {
		if only == "" && name == n.Settings().Network().Hub {
			continue
		}
		short, cancel := context.WithTimeout(ctx, 6*time.Second)
		var have string
		err := n.JSON(short, name, "GET", "/copies/latest", nil, &have)
		cancel()
		if err != nil {
			silent = append(silent, name)
		} else if savedName.MatchString(have) && have > rev {
			from, rev = name, have
		}
	}
	if rev == "" {
		text := "no machine has a checked copy of the hub"
		if len(silent) > 0 {
			text += ". No answer from " + strings.Join(silent, ", ")
		}
		if only == "" {
			hub := n.Settings().Network().Hub
			text += ". If " + hub + " does not come back, its artifacts and the history of the settings are lost. Every machine keeps its keys, its sites and crons, and the settings as they are now"
		}
		return "", "", errors.New(text)
	}
	return from, rev, nil
}

func recoverHub(c *cli.Ctx) error {
	n := c.Node
	if n.IsHub() {
		if !c.Has("--force") {
			if m, err := readMove(n.Data("hub-move.json")); err == nil && m.Step == "commit" {
				return cli.Fix("hub_move", fmt.Sprintf("this hub waits for %s to take over. Only recover if it is lost. Changes made there after the move may be lost", m.Target), "lynk admin recover --force", true)
			}
			return errors.New("this machine is the hub. Run recover on another one when the hub is lost")
		}
		m, err := readMove(n.Data("hub-move.json"))
		if err != nil || m.Step != "commit" {
			return errors.New("no committed hub move is waiting")
		}
		c.Note("Changes made on %s after the move may be lost.", m.Target)
		if err := n.JSON(c, n.Name, "POST", "/reclaim-hub", m.ID, nil); err != nil {
			return err
		}
		c.Set("hub", n.Name)
		c.Set("term", m.Term+2)
		c.Say("Recovered %s from its own data before the move.", n.Name)
		return nil
	}
	if !c.Has("--force") {
		for range 2 { // the second time for the hub that the first one names
			hub := n.Settings().Network().Hub
			ctx, cancel := context.WithTimeout(c, 6*time.Second)
			var l node.Look
			var moving string
			err := n.JSON(ctx, hub, "GET", "/look", nil, &l)
			if err == nil && l.Hub == hub {
				_ = n.JSON(ctx, hub, "GET", "/move-id", nil, &moving)
			}
			cancel()
			if err != nil {
				break
			}
			if moving != "" {
				// The next command is for this machine, and forcing it here would lose what the other one has.
				return cli.Fix("hub_move", hub+" still has everything and is moving the hub. Wait a minute. If the new hub is lost, run lynk admin recover --force on "+hub+", not here", "lynk admin status", false)
			}
			if l.Term <= n.Settings().Network().Term {
				return cli.Fix("hub_online", "the old hub still answers. Move the hub normally or force recovery", "lynk admin recover --force", true)
			}
			// The hub moved and this machine has not heard of it yet.
			var next settings.Files
			if err := n.JSON(c, hub, "GET", "/settings", nil, &next); err != nil {
				return err
			}
			if err := n.JSON(c, n.Name, "POST", "/term", next, nil); err != nil {
				return err
			}
			if n, err = node.OpenAt(n.Home); err != nil {
				return err
			}
			c.Node = n
		}
	}
	from, rev, err := newestCopy(c, n, c.Text("--from"))
	if err != nil {
		return err
	}
	c.Note("The newest copy is %s on %s.", rev, from)
	dir, e := os.MkdirTemp(n.Data(), "recover-")
	if e != nil {
		return e
	}
	defer func() {
		if _, e := os.Stat(n.Data("switch.json")); os.IsNotExist(e) {
			os.RemoveAll(dir)
		}
	}()
	_, e = client{c, n}.pull(from, rev, dir, "")
	if e != nil {
		return e
	}
	r := settings.Repo{Dir: filepath.Join(dir, "settings")}
	f, e := r.Load(c)
	if e != nil {
		return e
	}
	network := f.Network()
	network.Term = max(network.Term, n.Settings().Network().Term) + 1
	network.Hub = n.Name
	if network.Backup == n.Name {
		network.Backup = ""
	}
	if _, e := f.Machine(n.Name); e != nil {
		return e
	}
	f, e = r.Save(c, settings.Change{Base: f.Rev, By: n.Name, Why: "Recover the hub", Files: map[string]string{"network.yaml": settings.Encode(network), "machines/" + n.Name + ".yaml": settings.Encode(n.Me())}})
	if e != nil {
		return e
	}
	if e := store.Restored(c, filepath.Join(dir, "artifacts"), n.Name); e != nil {
		return e
	}
	if e := project.MergeVault(c, n, filepath.Join(dir, "vault")); e != nil {
		return e
	}
	var local node.Look
	if n.JSON(c, n.Name, "GET", "/look", nil, &local) == nil {
		if e := n.JSON(c, n.Name, "POST", "/recover-hub", filepath.Base(dir), nil); e != nil {
			return e
		}
	} else if e := n.Activate(f, dir); e != nil {
		return e
	}
	c.Set("copy", rev)
	if local.Machine == "" && os.Getenv("LYNK_HOME") == "" {
		if e := service.Restart(c, "lynk-gateway"); e != nil {
			return e
		}
		if e := service.Restart(c, "lynk"); e != nil {
			return e
		}
	}
	c.Say("Restored and checked %s. The other machines will follow this hub.", rev)
	return nil
}

func backupAlarm(ctx context.Context, d *node.Daemon) error {
	if len(d.Settings().Machines()) < 2 { // nowhere to keep one. The day starts when a second machine joins
		for _, file := range []string{"backup-watch", "backup-overdue"} {
			if err := os.Remove(d.Data(file)); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		return notify.Solved(ctx, d.Node, "hub/backup")
	}
	target := d.Settings().Network().Backup
	var b backupStatus
	d.Looks()[target].Part("backup", &b)
	path := d.Data("backup-watch")
	at, err := time.Parse(stamp, b.Last)
	if err != nil {
		info, e := os.Stat(path)
		if os.IsNotExist(e) {
			return node.WriteFile(path, nil)
		}
		if e != nil {
			return e
		}
		at = info.ModTime()
	} else {
		if err := node.WriteFile(path, nil); err != nil {
			return err
		}
		if err := os.Chtimes(path, at, at); err != nil {
			return err
		}
	}
	marker := d.Data("backup-overdue")
	if time.Since(at) < 24*time.Hour {
		if err := d.Tell("backup", b); err != nil {
			return err
		}
		if err := os.Remove(marker); os.IsNotExist(err) {
			return nil
		} else if err != nil {
			return err
		}
		return notify.Solved(ctx, d.Node, "hub/backup")
	}
	b.Problem = "No checked hub backup in the last day. Check lynk admin backup --status."
	if err := node.WriteFile(marker, nil); err != nil {
		return err
	}
	if err := d.Tell("backup", b); err != nil {
		return err
	}
	return notify.Report(ctx, d.Node, notify.Trouble{Key: "hub/backup", Title: "Hub backup overdue", Log: b.Problem})
}

func cleanUp(n *node.Node, start bool) error {
	if _, err := os.Stat(n.Data("switch.json")); !os.IsNotExist(err) {
		return node.ErrPaused
	}
	for _, base := range []string{n.Data(), n.Data("backups")} {
		entries, err := os.ReadDir(base)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			name := entry.Name()
			remove := strings.HasPrefix(name, ".deleting-")
			if start {
				for _, prefix := range []string{".part-", ".drill-", "move-", "final-", "recover-", "bundle-"} {
					if strings.HasPrefix(name, prefix) {
						remove = true
					}
				}
			}
			if s, ok := strings.CutPrefix(name, "old-hub-"); ok {
				if at, err := time.Parse(stamp, s); err == nil && time.Since(at) > 30*24*time.Hour {
					remove = true
				}
			}
			if remove {
				if err := os.RemoveAll(filepath.Join(base, name)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
