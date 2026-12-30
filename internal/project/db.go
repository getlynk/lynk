package project

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

var dockerCmd = docker.Command
var readyDocker = docker.Ready
var errDocker = errors.New("Docker could not complete the database operation. Check Docker and the project image")
var errOwnership = errors.New("this is not a local database made by LYNK. No changes made")
var identifier = regexp.MustCompile(`^lynk_[a-z0-9_]{1,49}$`)
var tableName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*(\.[a-zA-Z_][a-zA-Z0-9_]*)?\*?$`)

func checkDB(d *Database) error {
	if !validKey.MatchString(d.Key) || unsafeKey.MatchString(d.Key) || d.Key == d.Source || d.Dump != "" && d.Source != "" {
		return errors.New("give the local key and one separate source or dump command")
	}
	if d.Source != "" && (!validKey.MatchString(d.Source) || unsafeKey.MatchString(d.Source)) {
		return errors.New("source must name a key")
	}
	for _, k := range d.AllowRemote {
		_, also := d.Also[k]
		if !validKey.MatchString(k) || k == d.Key || also {
			return errors.New("allow_remote needs separate read-only key names")
		}
	}
	if d.File != "" && (!relative(d.File) || !envName(d.File)) {
		return errPrivate
	}
	if d.Clean != "" && (!relative(d.Clean) || !strings.HasSuffix(d.Clean, ".sql")) {
		return errors.New("clean must name a SQL file under projects")
	}
	for k, v := range d.Also {
		if !validKey.MatchString(k) || unsafeKey.MatchString(k) || k == d.Source || (k == d.Key || k == "DATABASE_URL" || k == "URL") && v != "{url}" || v != "{url}" && databaseAddress(k, v) {
			return errOwnership
		}
	}
	for _, t := range d.Without {
		if !tableName.MatchString(t) {
			return errors.New("without needs table names")
		}
	}
	if strings.HasPrefix(d.Image, "-") || strings.ContainsAny(d.Image, " \t\r\n") {
		return errors.New("check the database image")
	}
	return nil
}

type record struct {
	Copy
	OID       string
	Ports     []int
	Companion bool
	Migrate   bool
	Original  []byte
	Applied   map[string]string
	File      string
}

type dbState struct {
	Container      string
	Previous       map[string]record
	Owner          string
	Port           string
	Pending        *record
	Stage, Retired string
	Copies         map[string]record
}

type postgres struct {
	ctx       context.Context
	n         *node.Node
	p         Project
	box, port string
	dbState
}

const base = "lynk_base"

func dbFile(p Project) string {
	if p.Database.File != "" {
		return p.Database.File
	}
	if len(p.Env) > 0 {
		return p.Env[0]
	}
	return ".env"
}

func database(ctx context.Context, n *node.Node, p Project) (*postgres, error) {
	if p.Database == nil {
		return nil, errors.New("add database settings to this project first")
	}
	if e := checkDB(p.Database); e != nil {
		return nil, e
	}
	g := &postgres{ctx: ctx, n: n, p: p, box: "lynk-db-" + p.Name, dbState: dbState{Copies: map[string]record{}}}
	b, e := os.ReadFile(g.path())
	if os.IsNotExist(e) {
		return g, nil
	}
	if e != nil || json.Unmarshal(b, &g.dbState) != nil || g.Owner == "" || g.Copies == nil {
		return nil, errOwnership
	}
	for name, r := range g.Copies {
		_, err := strconv.ParseUint(r.OID, 10, 32)
		if !identifier.MatchString(name) || name != r.Name || err != nil {
			return nil, errOwnership
		}
	}
	return g, nil
}

func (g *postgres) path() string     { return g.n.Data("databases", g.p.Name+".json") }
func (g *postgres) save() error      { return node.WriteJSON(g.path(), g.dbState) }
func (g *postgres) password() string { return mark(g.n, g.Owner, "") }
func (g *postgres) address(name string) string {
	return "postgresql://postgres:" + g.password() + "@127.0.0.1:" + g.port + "/" + name
}

func (g *postgres) diagnostics() *report {
	root := g.p.dir(g.n)
	if c, ok := g.ctx.(*cli.Ctx); ok {
		if dir, e := rootOf(c, c.Dir); e == nil {
			root = dir
		}
	}
	return diagnostics(g.ctx, g.p, root, g.password())
}

func (g *postgres) run(stdin io.Reader, env []string, args ...string) (string, error) {
	cmd := dockerCmd(g.ctx, g.n, args...)
	if cmd == nil {
		return "", errDocker
	}
	cmd.Stdin = stdin
	cmd.Env = append(cmd.Environ(), env...)
	b, e := cmd.Output()
	if e != nil {
		r := g.diagnostics()
		r.log = nil // Probes may fail normally, such as before first creation.
		return "", r.failure(errDocker, e)
	}
	return strings.TrimSpace(string(b)), nil
}

func (g *postgres) ensure() error {
	if e := readyDocker(g.ctx, g.n); e != nil {
		return g.diagnostics().finish(errDocker, e)
	}
	if g.Owner == "" {
		g.Owner = rand.Text()
		if e := g.save(); e != nil {
			return e
		}
	}
	network, e := g.run(nil, nil, "network", "inspect", "--format", `{{index .Labels "lynk.database"}}`, g.box)
	if e != nil {
		if _, e = g.run(nil, nil, "network", "create", "--label", "lynk.database="+g.Owner, g.box); e != nil {
			return e
		}
		network, e = g.run(nil, nil, "network", "inspect", "--format", `{{index .Labels "lynk.database"}}`, g.box)
		if e != nil {
			return e
		}
	}
	if network != g.Owner {
		return errOwnership
	}
	inspect := func() (string, error) {
		return g.run(nil, nil, "inspect", "--type", "container", "--format", `{{index .Config.Labels "lynk.database"}} {{.State.Running}} {{.Id}}`, g.box)
	}
	info, e := inspect()
	created := e != nil
	if e != nil {
		if g.Port == "" {
			l, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				return err
			}
			g.Port = strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
			l.Close()
			if err = g.save(); err != nil {
				return err
			}
		}
		image := g.p.Database.Image
		if image == "" {
			image = "postgres:18"
		}
		_, e = g.run(nil, []string{"POSTGRES_PASSWORD=" + g.password()}, "run", "--log-driver=none", "-d", "--name", g.box, "--network", g.box, "--label", "lynk.database="+g.Owner, "--restart", "unless-stopped", "-e", "POSTGRES_PASSWORD", "-p", "127.0.0.1:"+g.Port+":5432", image, "-c", "wal_level=logical")
		if e != nil {
			return e
		}
		info, e = inspect()
	}
	if e != nil {
		return e
	}
	parts := strings.Fields(info)
	if len(parts) != 3 || parts[0] != g.Owner {
		return errOwnership
	}
	replaced := created || g.Container != "" && g.Container != parts[2]
	rebuild := replaced && len(g.Copies) > 0
	if replaced {
		// A replacement has a new catalog. OIDs can be reused. Keep only
		// encrypted env backups so removing a rebuilt copy can still undo edits.
		if g.Previous == nil {
			g.Previous = map[string]record{}
		}
		for id, r := range g.Copies {
			if r.Original != nil {
				g.Previous[id] = record{Original: r.Original, Applied: r.Applied, File: r.File}
			}
		}
		g.Copies = map[string]record{}
		g.Pending = nil
		g.Stage = ""
		g.Retired = ""
	}
	if g.Container != parts[2] {
		g.Container = parts[2]
		if e := g.save(); e != nil {
			return e
		}
	}
	if parts[1] == "false" {
		if _, e = g.run(nil, nil, "start", g.box); e != nil {
			return e
		}
	}
	connected, e := g.run(nil, nil, "inspect", "--type", "container", "--format", `{{range $name, $_ := .NetworkSettings.Networks}}{{println $name}}{{end}}`, g.box)
	if e != nil {
		return e
	}
	if !slices.Contains(strings.Fields(connected), g.box) {
		if _, e = g.run(nil, nil, "network", "connect", g.box, g.box); e != nil {
			return e
		}
	}
	for i := 0; i < 60; i++ {
		if _, e = g.run(nil, nil, "exec", g.box, "pg_isready", "-h", "127.0.0.1", "-U", "postgres"); e == nil {
			break
		}
		select {
		case <-g.ctx.Done():
			return g.ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	if e != nil {
		return e
	}
	address, e := g.run(nil, nil, "port", g.box, "5432/tcp")
	if e != nil {
		return e
	}
	host, port, e := net.SplitHostPort(address)
	num, _ := strconv.Atoi(port)
	if e != nil || host != "127.0.0.1" || num < 1 || num > 65535 {
		return errOwnership
	}
	if g.Port != "" && port != g.Port {
		return errOwnership
	}
	g.port = port
	if g.Port == "" {
		g.Port = port
		if e = g.save(); e != nil {
			return e
		}
	}
	if e := g.recoverSwap(); e != nil {
		return e
	}
	if rebuild && g.p.Database.Source == "" && g.p.Database.Dump == "" {
		return g.fresh(record{Copy: Copy{Name: base, From: time.Now()}}, func(string) error { return nil })
	}
	return nil
}

func (g *postgres) sql(db, query string) (string, error) {
	if db != "postgres" && !identifier.MatchString(db) {
		return "", errOwnership
	}
	return g.run(strings.NewReader(query), nil, "exec", "-i", g.box, "psql", "-XqAt", "-U", "postgres", "-v", "ON_ERROR_STOP=1", "-d", db)
}

func (g *postgres) oid(name string) (string, error) {
	if !identifier.MatchString(name) {
		return "", errOwnership
	}
	return g.sql("postgres", "SELECT oid FROM pg_database WHERE datname='"+name+"';")
}

func (g *postgres) verify(name string) error {
	oid, e := g.oid(name)
	if e != nil {
		return e
	}
	if oid == "" || g.Copies[name].OID != oid {
		return errOwnership
	}
	return nil
}

func (g *postgres) remove(r record) error {
	if r.Name == base || r.OID == "" {
		return errOwnership
	}
	if e := g.verify(r.Name); e != nil {
		return e
	}
	if r.Companion {
		if e := g.hook(r, "down"); e != nil {
			return e
		}
	}
	if e := g.restore(r); e != nil {
		return e
	}
	delete(g.Previous, r.Name)
	return g.drop(r)
}

func (g *postgres) drop(r record) error {
	if _, e := g.sql("postgres", "DROP DATABASE "+r.Name+";"); e != nil {
		return e
	}
	delete(g.Copies, r.Name)
	return g.save()
}

func (g *postgres) fresh(r record, load func(string) error) error {
	name := r.Name
	old, exists := g.Copies[name]
	if exists {
		if e := g.verify(name); e != nil {
			return e
		}
	} else if oid, e := g.oid(name); e != nil || oid != "" {
		return errOwnership
	}
	fresh := "lynk_stage_" + strings.ToLower(rand.Text())
	retired := fresh + "_old"
	query := "CREATE DATABASE " + fresh
	if name != base {
		if e := g.verify(base); e != nil {
			return node.Fix("db_template", "no clean template here", "lynk db refresh", true)
		}
		query += " TEMPLATE " + base
	}
	g.Stage = fresh
	if e := g.save(); e != nil {
		return e
	}
	defer func() {
		old := g.ctx
		ctx, cancel := context.WithTimeout(context.WithoutCancel(old), 15*time.Second)
		defer cancel()
		g.ctx = ctx
		defer func() { g.ctx = old }()
		_ = g.recoverSwap()
	}()
	if _, e := g.sql("postgres", query+";"); e != nil {
		return e
	}
	if e := load(fresh); e != nil {
		return e
	}
	oid, e := g.oid(fresh)
	if e != nil || oid == "" {
		return errOwnership
	}
	r.OID = oid
	rename := "ALTER DATABASE " + fresh + " RENAME TO " + name + ";"
	if exists {
		if old.Companion {
			if e = g.hook(old, "down"); e != nil {
				return e
			}
		}
		g.Retired = retired
		rename = "BEGIN; ALTER DATABASE " + name + " RENAME TO " + retired + "; " + rename + " COMMIT;"
	}
	g.Pending = &r
	if e = g.save(); e != nil {
		return e
	}
	if _, e = g.sql("postgres", rename); e != nil {
		return fmt.Errorf("cannot switch copies. Stop programs using the old one and retry: %w", e)
	}
	return g.recoverSwap()
}

// The rename is atomic in Postgres. A crash can leave either OID at the final name.
func (g *postgres) recoverSwap() error {
	if g.Stage == "" && g.Pending == nil && g.Retired == "" {
		return nil
	}
	if r := g.Pending; r != nil {
		oid, e := g.oid(r.Name)
		if e != nil {
			return e
		}
		switch oid {
		case r.OID:
			g.Copies[r.Name] = *r
		case g.Copies[r.Name].OID:
		default:
			return errOwnership
		}
	}
	for _, name := range []string{g.Stage, g.Retired} {
		if name == "" {
			continue
		}
		if !identifier.MatchString(name) || !strings.HasPrefix(name, "lynk_stage_") {
			return errOwnership
		}
		if _, e := g.sql("postgres", "DROP DATABASE IF EXISTS "+name+";"); e != nil {
			return e
		}
	}
	g.Pending = nil
	g.Stage = ""
	g.Retired = ""
	return g.save()
}

func (g *postgres) vars(r record) map[string]string {
	addr := g.address(r.Name)
	m := map[string]string{g.p.Database.Key: addr}
	for k, v := range g.p.Database.Also {
		v = strings.ReplaceAll(v, "{url}", addr)
		for i, port := range r.Ports {
			v = strings.ReplaceAll(v, fmt.Sprintf("{port%d}", i), strconv.Itoa(port))
		}
		m[k] = v
	}
	return m
}

func (g *postgres) hook(r record, action string) error {
	d := g.p.Database
	step := d.Migrate
	if action != "" {
		step = d.Compose
	}
	if step == "" {
		return nil
	}
	if e := g.verifyHook(r); e != nil {
		return e
	}
	cmd := exec.CommandContext(g.ctx, "sh", "-ec", step)
	cmd.Dir = r.For
	if action != "" {
		cmd = exec.CommandContext(g.ctx, "sh", "-ec", step+" \"$1\"", "lynk", action)
		cmd.Dir = r.For
		if action == "down" && missing(r.For) {
			cmd.Dir = g.p.dir(g.n)
		}
	}
	// A deleted worktree's containers go down from the main checkout. That one may
	// have files for production, which must not keep the containers running.
	if cmd.Dir == r.For {
		if e := g.checkAddresses(cmd.Dir, r.Name); e != nil {
			return e
		}
	}
	cmd.Env = []string{"PATH=" + g.n.Data("own", "bin") + ":" + os.Getenv("PATH"), "HOME=" + g.n.Home, "CHECKOUT=" + cmd.Dir, "POSTGRES=" + g.box, "DB=" + r.Name, "URL=" + g.address(r.Name), "DATABASE_URL=" + g.address(r.Name)}
	if action != "" {
		cmd.Env = append(cmd.Env, "NETWORK="+g.box, "POSTGRES_PASSWORD="+g.password())
	}
	if host := g.n.Me().Docker; host != "" {
		cmd.Env = append(cmd.Env, "DOCKER_HOST="+host)
	}
	for i, port := range r.Ports {
		cmd.Env = append(cmd.Env, fmt.Sprintf("PORT%d=%d", i, port))
	}
	for k, v := range g.vars(r) {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	what := "database migration failed"
	if action != "" {
		what = "database companion " + action + " failed"
	}
	return diagnostics(g.ctx, g.p, cmd.Dir, g.password()).run(cmd, errors.New(what))
}

func (g *postgres) verifyHook(r record) error {
	if !identifier.MatchString(r.Name) || r.Name == base || g.port == "" || g.Owner == "" {
		return errOwnership
	}
	return g.verify(r.Name)
}

func (g *postgres) point(r record) error {
	if r.For == "" {
		return nil
	}
	if e := g.verify(r.Name); e != nil {
		return e
	}
	done, e := lock(g.ctx, g.n, "env:"+r.For)
	if e != nil {
		return e
	}
	defer done()
	file := dbFile(g.p)
	s, _, e := readPrivate(g.ctx, r.For, file)
	if e != nil {
		return e
	}
	m := g.vars(r)
	for k, v := range m {
		m[k] = quote(v)
	}
	next, e := update(s, m)
	if e != nil || next == s {
		return e
	}
	if e = g.remember(&r, file, s, m); e != nil {
		return e
	}
	return writePrivate(g.ctx, r.For, file, s, next)
}

func copyName(root, name string) string {
	if name != "" {
		return "lynk_named_" + strings.ReplaceAll(name, "-", "_")
	}
	return "lynk_tree_" + digest([]byte(root))[:16]
}

func (g *postgres) makeCopy(root, name, verb string, days int) error {
	if name != "" && strings.HasPrefix(name, "lynk_named_") {
		name = strings.ReplaceAll(strings.TrimPrefix(name, "lynk_named_"), "_", "-")
	}
	if name != "" && settings.GoodName(name) != nil {
		return errors.New("use a short copy name with letters, digits and dashes")
	}
	id := copyName(root, name)
	r, exists := g.Copies[id]
	if !exists && verb != "add" && verb != "ready" {
		return node.Fix("db_missing", "this copy does not exist", strings.TrimSpace("lynk db add "+name), false)
	}
	if exists && verb == "add" {
		return node.Fix("db_exists", "that copy exists. Resetting it replaces its contents", strings.TrimSpace("lynk db reset "+name), true)
	}
	if exists && r.For != "" && r.For != root {
		return errOwnership
	}
	if verb == "rm" {
		return g.remove(r)
	}
	if !exists {
		r = g.Previous[id]
		r.Name = id
		if name == "" {
			r.For = root
			if !private(g.ctx, root, dbFile(g.p)) {
				return errPrivate
			}
		}
		if days == 0 && name != "" {
			days = 7
		}
		if days < 0 || days > 3650 {
			return errors.New("choose 1 to 3650 days")
		}
		if days > 0 {
			r.Until = time.Now().AddDate(0, 0, days)
		}
		if g.p.Database.Compose != "" || len(g.p.Database.Also) > 0 {
			var held []net.Listener
			defer func() {
				for _, l := range held {
					l.Close()
				}
			}()
			for len(r.Ports) < 3 {
				l, e := net.Listen("tcp4", "127.0.0.1:0")
				if e != nil {
					return e
				}
				held = append(held, l)
				port := l.Addr().(*net.TCPAddr).Port
				free := true
				for _, x := range g.Copies {
					if slices.Contains(x.Ports, port) {
						free = false
					}
				}
				if free {
					r.Ports = append(r.Ports, port)
				}
			}
		}
	}
	if !exists || verb == "reset" {
		r.From = g.Copies[base].From
		r.Migrate = name == ""
		if e := g.fresh(r, func(string) error { return nil }); e != nil {
			return e
		}
		r = g.Copies[id]
	}
	if e := g.point(r); e != nil {
		return e
	}
	r = g.Copies[id]
	restart := r.Migrate && r.Companion
	if r.Migrate {
		if e := g.hook(r, ""); e != nil {
			return e
		}
		r.Migrate = false
		g.Copies[id] = r
		if e := g.save(); e != nil {
			return e
		}
	}
	if (verb == "start" || restart) && g.p.Database.Compose != "" {
		if e := g.hook(r, "up"); e != nil {
			return e
		}
		r.Companion = true
		g.Copies[id] = r
		return g.save()
	}
	return nil
}

func withDB(ctx context.Context, n *node.Node, p Project, fn func(*postgres) error) error {
	done, e := lock(ctx, n, "db:"+p.Name)
	if e != nil {
		return e
	}
	defer done()
	g, e := database(ctx, n, p)
	if e != nil {
		return e
	}
	if e = g.ensure(); e != nil {
		return e
	}
	return fn(g)
}

func prepareDB(c *cli.Ctx, p Project, root string) error {
	return withDB(c, c.Node, p, func(g *postgres) error {
		if _, ok := g.Copies[base]; !ok {
			if p.Database.Source != "" || p.Database.Dump != "" {
				return node.Fix("db_template", "no local template. Choose a machine or refresh from production", "lynk db refresh --from production", true)
			}
			if e := g.fresh(record{Copy: Copy{Name: base, From: time.Now()}}, func(string) error { return nil }); e != nil {
				return e
			}
		}
		return g.makeCopy(root, "", "ready", 0)
	})
}

func dbCommand(verb string) func(*cli.Ctx) error {
	return func(c *cli.Ctx) error {
		if verb == "list" {
			all := dbReport(c, c.Node, false)
			c.Set("databases", all)
			for p, rs := range all {
				for _, r := range rs {
					c.Say("%s  %s  %s  %s", copyLabel(r), p, copySize(r.Size), r.From.Format(time.DateTime))
				}
			}
			return nil
		}
		p, root, e := here(c, c.Node, c.Dir)
		if e != nil {
			return e
		}
		if p.Database == nil {
			return errors.New("this project has no database settings")
		}
		if verb != "refresh" && c.Text("name") == "" && p.liveMain(c, c.Node, root) {
			return errLive
		}
		if verb == "refresh" {
			return refresh(c, p, root)
		}
		e = withDB(c, c.Node, p, func(g *postgres) error { return g.makeCopy(root, c.Text("name"), verb, c.Int("--days")) })
		if e == nil {
			c.Say("%s  %s", p.Name, copyName(root, c.Text("name")))
		}
		return e
	}
}

func dbReport(ctx context.Context, n *node.Node, sweep bool) Databases {
	out := Databases{}
	eachProject(n, func(p Project) {
		if p.Database == nil {
			return
		}
		g, e := database(ctx, n, p)
		if e != nil || len(g.Copies) == 0 && g.Stage == "" {
			return
		}
		running := g.running()
		if sweep && running && g.Stage != "" {
			_ = withDB(ctx, n, p, func(*postgres) error { return nil })
		}
		for id, r := range g.Previous { // of a worktree that is gone too
			if _, exists := g.Copies[id]; sweep && running && !exists && g.expired(r) {
				_ = withDB(ctx, n, p, func(current *postgres) error {
					delete(current.Previous, id)
					return current.save()
				})
			}
		}
		sizes := map[string]int64{}
		if running {
			rows, _ := g.sql("postgres", "SELECT datname,pg_database_size(datname) FROM pg_database WHERE datname LIKE 'lynk_%';")
			for row := range strings.SplitSeq(rows, "\n") {
				name, size, _ := strings.Cut(row, "|")
				sizes[name], _ = strconv.ParseInt(size, 10, 64)
			}
		}
		for _, r := range g.Copies {
			if sweep && running && g.expired(r) {
				e = withDB(ctx, n, p, func(current *postgres) error {
					return current.expire(r)
				})
				if e == nil {
					continue
				}
			}
			if r.For != "" {
				r.Dir, _ = n.FromHome(r.For)
				r.Main = r.For == p.dir(n)
			}
			r.Size = sizes[r.Name]
			out[p.Name] = append(out[p.Name], r.Copy)
		}
	})
	return out
}

func (g *postgres) running() bool {
	info, _ := g.run(nil, nil, "inspect", "--type", "container", "--format", `{{index .Config.Labels "lynk.database"}} {{.State.Running}}`, g.box)
	return info == g.Owner+" true"
}

func missing(path string) bool { _, e := os.Stat(path); return os.IsNotExist(e) }
func registerDB(d *node.Daemon) {
	d.Every("databases", 5*time.Minute, func(ctx context.Context) error { return d.Tell("databases", dbReport(ctx, d.Node, true)) })
	d.Mux.HandleFunc("GET /db/{name}", func(w http.ResponseWriter, r *http.Request) {
		p, e := Get(d.Settings(), r.PathValue("name"))
		if e != nil {
			http.Error(w, "unknown project", 404)
			return
		}
		w.Header().Set("Trailer", "Lynk-Complete")
		e = withDB(r.Context(), d.Node, p, func(g *postgres) error { return g.dump(w) })
		if e == nil {
			w.Header().Set("Lynk-Complete", "yes")
		}
	})
	d.Mux.HandleFunc("POST /db/{name}", func(w http.ResponseWriter, r *http.Request) {
		p, e := Get(d.Settings(), r.PathValue("name"))
		if e != nil {
			http.Error(w, "unknown project", 404)
			return
		}
		e = withDB(r.Context(), d.Node, p, func(g *postgres) error {
			return g.load(r.Body, func() bool { return true })
		})
		if e != nil {
			http.Error(w, "template refresh failed on "+d.Name+": "+e.Error(), 500)
			return
		}
		node.Reply(w, true)
	})
}

// Missing mount points and unpruned Git worktrees are not evidence of removal.
func (g *postgres) expired(r record) bool {
	if r.Name == base || r.Name == "" {
		return false
	}
	if r.For == "" {
		return !r.Until.IsZero() && time.Now().After(r.Until)
	}
	if !missing(r.For) {
		return !r.Until.IsZero() && time.Now().After(r.Until) && !inUse(g.ctx, r.For)
	}
	if _, e := os.ReadDir(filepath.Dir(r.For)); e != nil {
		return false
	}
	dirs := trees(g.ctx, g.p.dir(g.n))
	return len(dirs) > 0 && !slices.Contains(dirs, r.For)
}

func copyLabel(r Copy) string {
	if r.For != "" {
		return r.For
	}
	if r.Name == base {
		return "shared template"
	}
	if name, ok := strings.CutPrefix(r.Name, "lynk_named_"); ok {
		return strings.ReplaceAll(name, "_", "-")
	}
	return r.Name
}
func copySize(n int64) string {
	f := float64(n)
	units := []string{"bytes", "KB", "MB", "GB", "TB"}
	for f >= 1000 && len(units) > 1 {
		f /= 1000
		units = units[1:]
	}
	if units[0] == "bytes" || f >= 100 {
		return fmt.Sprintf("%.0f %s", f, units[0])
	}
	return fmt.Sprintf("%.1f %s", f, units[0])
}

func (g *postgres) expire(r record) error {
	now := g.Copies[r.Name]
	if now.OID != r.OID || !g.expired(now) {
		return errOwnership
	}
	if err := g.verify(r.Name); err != nil {
		return err
	}
	if now.Companion && now.For != "" && missing(now.For) {
		if err := g.hook(now, "down"); err != nil {
			return err
		}
		now.Companion = false
		g.Copies[now.Name] = now
		if err := g.save(); err != nil {
			return err
		}
	}
	if err := g.quiet(r); err != nil {
		return err
	}
	return g.remove(now)
}

var errCopyBusy = errors.New("copy still in use")

// quiet fails while a program is connected to the copy.
func (g *postgres) quiet(r record) error {
	busy, e := g.sql("postgres", "SELECT count(*) FROM pg_stat_activity WHERE datid="+r.OID+";")
	if e != nil || busy != "0" {
		return errCopyBusy
	}
	return nil
}
