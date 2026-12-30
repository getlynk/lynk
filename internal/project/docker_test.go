package project

import (
	"bytes"
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/getlynk/lynk/internal/node"
)

// Use a local image only. The data directory is memory-backed and goes away
// with the one test container, including when an assertion fails.
func TestPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("Docker integration")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	if exec.CommandContext(ctx, "docker", "image", "inspect", "postgres:18").Run() != nil {
		t.Skip("no local postgres:18 image")
	}
	if !Isolated(t) {
		return
	}
	n := &node.Node{Home: t.TempDir()}
	key, err := age.GenerateX25519Identity()
	must(t, err)
	n.Vault = key.String()
	name := "lynk-test-" + strings.ToLower(rand.Text())
	p := Project{Name: name, Database: &Database{Key: "LOCAL_DB", Image: "postgres:18", Without: []string{"events"}}}
	g, e := database(ctx, n, p)
	must(t, e)
	g.box = name
	old, ready := dockerCmd, readyDocker
	defer func() { dockerCmd, readyDocker = old, ready }()
	created := false
	networkCreated := false
	defer func() {
		if networkCreated {
			c, stop := context.WithTimeout(context.Background(), 15*time.Second)
			defer stop()
			if exec.CommandContext(c, "docker", "network", "rm", name).Run() != nil {
				t.Error("could not remove test network", name)
			}
		}
	}()
	defer func() {
		if created {
			c, stop := context.WithTimeout(context.Background(), 15*time.Second)
			defer stop()
			if exec.CommandContext(c, "docker", "rm", "-fv", name).Run() != nil {
				t.Error("could not remove test container", name)
			}
		}
	}()
	readyDocker = func(context.Context, *node.Node) error { return nil }
	psql, _ := exec.LookPath("psql")
	dockerCmd = func(ctx context.Context, n *node.Node, args ...string) *exec.Cmd {
		// Use the test container's verified loopback port when a local
		// client is available. Starting docker exec for every query is slow.
		if psql != "" && g.port != "" && len(args) >= 4 && args[0] == "exec" && args[1] == "-i" && args[2] == name && args[3] == "psql" {
			cmd := exec.CommandContext(ctx, psql, args[4:]...)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "PGHOST=127.0.0.1", "PGPORT=" + g.port, "PGPASSWORD=" + g.password()}
			return cmd
		}
		if args[0] == "network" && args[1] == "create" {
			networkCreated = true
		}
		if args[0] == "run" {
			args = append([]string{"run", "--pull=never", "--tmpfs", "/var/lib/postgresql:rw,size=256m"}, args[1:]...)
			created = true
		}
		return exec.CommandContext(ctx, "docker", args...)
	}
	must(t, g.ensure())
	if _, e := g.run(nil, nil, "exec", name, "pg_isready", "-U", "postgres", "-h", name); e != nil {
		t.Fatal("database name does not resolve on the companion network")
	}
	must(t, g.fresh(record{Copy: Copy{Name: base, From: time.Now()}}, func(name string) error {
		_, e := g.sql(name, "CREATE TABLE events(i int); INSERT INTO events VALUES (1); CREATE TABLE jobs(i int); INSERT INTO jobs VALUES (1);")
		return e
	}))
	var b bytes.Buffer
	must(t, g.dump(&b))
	before := g.Copies[base].OID
	if g.load(bytes.NewReader(b.Bytes()), func() bool { return false }) == nil || g.Copies[base].OID != before {
		t.Fatal("promoted a failed dump")
	}
	p.Database.Clean = "example.sql"
	put(t, n.Data("own", "projects"), "example.sql", "DELETE FROM jobs;")
	must(t, g.load(&b, func() bool { return true }))
	root := repo(t)
	const previous = "LOCAL_DB='postgres://example.invalid/old' # preserved\n"
	put(t, root, ".env", previous)
	p.Database.Migrate = `expected="$LOCAL_DB"; . ./.env; test "$LOCAL_DB" = "$expected"; test "$DB" != lynk_base; touch migrated`
	p.Database.Also = map[string]string{"OTHER": "{url}"}
	put(t, root, ".env.local", "OTHER_ADDR=postgres://example.invalid/remote\n")
	if e := g.makeCopy(root, "", "ready", 0); e == nil || !strings.Contains(e.Error(), "OTHER_ADDR") || !missing(filepath.Join(root, "migrated")) {
		t.Fatal("ran unsafe hook")
	}
	p.Database.AllowRemote = []string{"OTHER_ADDR"}
	must(t, g.makeCopy(root, "", "ready", 0))
	if missing(filepath.Join(root, "migrated")) {
		t.Fatal("did not retry migration")
	}
	id := copyName(root, "")
	got, e := g.sql(id, "SELECT count(*) FROM jobs UNION ALL SELECT count(*) FROM events;")
	must(t, e)
	if got != "0\n0" {
		t.Fatal("data cleanup failed")
	}
	first := g.Copies[id]
	must(t, g.makeCopy(root, "", "reset", 0))
	if g.Copies[id].OID == first.OID {
		t.Fatal("reset did not replace the copy")
	}
	must(t, g.makeCopy(root, "", "rm", 0))
	if read(t, root, ".env") != previous {
		t.Fatal("original not restored")
	}
	p.Database.Migrate = ""
	must(t, g.makeCopy(root, "", "add", 1))
	expiring := g.Copies[id]
	expiring.Until = time.Now().Add(-time.Hour)
	g.Copies[id] = expiring
	oldUse := inUse
	inUse = func(context.Context, string) bool { return false }
	e = g.expire(expiring)
	inUse = oldUse
	must(t, e)
	if read(t, root, ".env") != previous {
		t.Fatal("expiry lost original address")
	}
	companionExpiry(t, g, root)
	parked(t, g)
	child, stop := context.WithCancel(ctx)
	g.ctx = child
	if e := g.fresh(record{Copy: Copy{Name: base}}, func(string) error { stop(); return child.Err() }); e == nil {
		t.Fatal("expected cancellation")
	}
	g.ctx = ctx
	stages, e := g.sql("postgres", "SELECT count(*) FROM pg_database WHERE datname LIKE 'lynk_stage_%';")
	must(t, e)
	if stages != "0" {
		t.Fatal("left a stage")
	}
	g.Stage = "lynk_stage_interrupted"
	_, e = g.sql("postgres", "CREATE DATABASE "+g.Stage+";")
	must(t, e)
	oldBase := g.Copies[base]
	pending := oldBase
	pending.OID, e = g.oid(g.Stage)
	must(t, e)
	g.Pending = &pending
	must(t, g.save())
	must(t, g.recoverSwap())
	if g.Copies[base].OID != oldBase.OID {
		t.Fatal("lost old copy")
	}
	g.Stage = "lynk_stage_interrupted"
	g.Retired = g.Stage + "_old"
	g.Pending = &pending
	_, e = g.sql("postgres", "CREATE DATABASE "+g.Stage+";")
	must(t, e)
	pending.OID, e = g.oid(g.Stage)
	must(t, e)
	must(t, g.save())
	_, e = g.sql("postgres", "BEGIN; ALTER DATABASE "+base+" RENAME TO "+g.Retired+"; ALTER DATABASE "+g.Stage+" RENAME TO "+base+"; COMMIT;")
	must(t, e)
	restarted, e := database(ctx, n, p)
	must(t, e)
	restarted.box = name
	must(t, restarted.ensure())
	must(t, restarted.verify(base))
	_, e = g.run(nil, nil, "restart", name)
	must(t, e)
	must(t, restarted.ensure())
	if _, e = g.run(nil, nil, "rm", "-fv", name); e != nil {
		t.Fatal(e)
	}
	created = false
	must(t, restarted.ensure())
	if len(restarted.Copies) != 1 {
		t.Fatal("kept old catalog")
	}
	must(t, restarted.verify(base))
	must(t, restarted.fresh(record{Copy: Copy{Name: base}}, func(string) error { return nil }))
	must(t, restarted.verify(base))
	if restarted.port != g.port {
		t.Fatal("changed port")
	}
}

func companionExpiry(t *testing.T, g *postgres, src string) {
	main := g.p.dir(g.n)
	must(t, os.MkdirAll(filepath.Dir(main), 0700))
	gitOK(t, g.n.Home, "clone", src, main)
	work := filepath.Join(t.TempDir(), "feature")
	gitOK(t, main, "worktree", "add", "--detach", work)
	script := g.n.Data("own", "bin", "example")
	put(t, filepath.Dir(script), "example", `#!/bin/sh
set -eu
test "$POSTGRES" = "$NETWORK"
test -n "$POSTGRES_PASSWORD"
test -n "$PORT1"
test "$CHECKOUT" = "$PWD"
case "$1" in
 up) test -f "$CHECKOUT/.env" ;;
 down) touch "$CHECKOUT/companion-stopped" ;;
esac
`)
	must(t, os.Chmod(script, 0700))
	g.p.Database.Compose = "example"
	must(t, g.makeCopy(work, "", "ready", 0))
	must(t, g.makeCopy(work, "", "start", 0))
	r := g.Copies[copyName(work, "")]
	if !r.Companion || g.expired(r) {
		t.Fatal("unexpected companion state")
	}
	gitOK(t, main, "worktree", "remove", "--force", work)
	put(t, main, ".env.production.local", "DATABASE_URL=postgres://example.invalid/production\n")
	must(t, g.expire(r))
	if missing(filepath.Join(main, "companion-stopped")) {
		t.Fatal("down did not run from main")
	}
	if oid, e := g.oid(r.Name); e != nil || oid != "" {
		t.Fatal("copy not removed")
	}
}

// The original address could be production. Whoever comes back to an unused worktree must not reach it by surprise.
func parked(t *testing.T, g *postgres) {
	work := filepath.Join(t.TempDir(), "unused")
	gitOK(t, g.p.dir(g.n), "worktree", "add", "--detach", work)
	const original = "LOCAL_DB=postgres://example.invalid/production\n"
	put(t, work, ".env", original)
	put(t, work, ".env.local", "")
	must(t, g.makeCopy(work, "", "ready", 0))
	must(t, g.makeCopy(work, "", "start", 0))
	local := read(t, work, ".env")
	id := copyName(work, "")
	r := g.Copies[id]
	oldUse := inUse
	defer func() { inUse = oldUse }()
	inUse = func(context.Context, string) bool { return true }
	if g.park(r) == nil {
		t.Fatal("dropped a copy in use")
	}
	inUse = func(context.Context, string) bool { return false }
	later := r
	later.Until = time.Now().Add(time.Hour)
	g.Copies[id] = later
	if g.park(later) == nil {
		t.Fatal("dropped a copy that was asked to stay")
	}
	g.Copies[id] = r
	busy := dockerCmd(g.ctx, g.n, "exec", g.box, "psql", "-U", "postgres", "-d", id, "-c", "SELECT pg_sleep(60)")
	must(t, busy.Start())
	defer busy.Process.Kill()
	for g.quiet(r) == nil && g.ctx.Err() == nil {
		time.Sleep(20 * time.Millisecond)
	}
	if g.park(r) != errCopyBusy {
		t.Fatal("dropped a connected copy")
	}
	_, e := g.sql("postgres", "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datid="+r.OID+";")
	must(t, e)
	must(t, g.park(r))
	if oid, e := g.oid(id); e != nil || oid != "" || read(t, work, ".env") != local || missing(filepath.Join(work, "companion-stopped")) {
		t.Fatal("copy not parked")
	}
	must(t, g.makeCopy(work, "", "ready", 0))
	if read(t, work, ".env") != local {
		t.Fatal("came back at another address")
	}
	must(t, g.makeCopy(work, "", "rm", 0))
	if read(t, work, ".env") != original || g.Previous[id].Original != nil {
		t.Fatal("lost the original address")
	}
}
