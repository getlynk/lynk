package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
)

var place = machine.Place
var errDump = errors.New("the dump did not finish. The old template is unchanged")

func dumpArgs(d *Database) []string {
	args := []string{"pg_dump", "--format=custom", "--no-owner", "--no-acl", "--no-password"}
	for _, t := range d.Without {
		args = append(args, "--exclude-table-data="+t)
	}
	return args
}

func (g *postgres) dump(w io.Writer) error {
	if e := g.verify(base); e != nil {
		return e
	}
	args := append([]string{"exec", g.box}, dumpArgs(g.p.Database)...)
	cmd := dockerCmd(g.ctx, g.n, append(args, "-U", "postgres", "-d", base)...)
	if cmd == nil {
		return errDocker
	}
	cmd.Stdout = w
	return g.diagnostics().run(cmd, errDump)
}

func pgEnv(address string) ([]string, error) {
	u, e := url.Parse(address)
	if e != nil || u.User == nil || u.Hostname() == "" || u.Scheme != "postgres" && u.Scheme != "postgresql" || !strings.HasPrefix(u.Path, "/") || len(u.Path) < 2 || strings.ContainsAny(u.Path, "=\r\n ") {
		return nil, errors.New("source must be a Postgres URL")
	}
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	if p, e := strconv.Atoi(port); e != nil || p < 1 || p > 65535 {
		return nil, errDump
	}
	ssl := u.Query().Get("sslmode")
	if ssl == "" {
		ssl = "require"
	}
	pass, _ := u.User.Password()
	return []string{"PGHOST=" + u.Hostname(), "PGPORT=" + port, "PGUSER=" + u.User.Username(), "PGPASSWORD=" + pass, "PGDATABASE=" + u.Path[1:], "PGSSLMODE=" + ssl, "PGOPTIONS=-c default_transaction_read_only=on", "PGCONNECT_TIMEOUT=15"}, nil
}

func production(ctx context.Context, n *node.Node, p Project, root string, w io.Writer) error {
	d := p.Database
	if e := checkDB(d); e != nil {
		return e
	}
	var cmd *exec.Cmd
	if d.Dump != "" {
		cmd = exec.CommandContext(ctx, "sh", "-ec", d.Dump)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "PATH="+n.Data("own", "bin")+":"+os.Getenv("PATH"), "CHECKOUT="+root, "PGOPTIONS=-c default_transaction_read_only=on", "LYNK_WITHOUT="+strings.Join(d.Without, ","))
	} else {
		if d.Source == "" {
			return errors.New("set a production source key or a dump command first")
		}
		s, _, e := readPrivate(ctx, root, dbFile(p))
		if e != nil {
			return e
		}
		m, e := values(s)
		if e != nil {
			return e
		}
		env, e := pgEnv(value(m[d.Source]))
		if e != nil {
			return e
		}
		image := d.Image
		if image == "" {
			image = "postgres:18"
		}
		args := []string{"run", "--rm", "--log-driver=none", "-i"}
		for _, kv := range env {
			k, _, _ := strings.Cut(kv, "=")
			args = append(args, "-e", k)
		}
		args = append(args, image)
		args = append(args, dumpArgs(d)...)
		cmd = dockerCmd(ctx, n, args...)
		if cmd == nil {
			return errDocker
		}
		cmd.Env = append(cmd.Environ(), env...)
	}
	cmd.Stdout = w
	return diagnostics(ctx, p, root).run(cmd, errDump)
}

func (g *postgres) load(src io.Reader, complete func() bool) error {
	return g.fresh(record{Copy: Copy{Name: base, From: time.Now()}}, func(staging string) error {
		cmd := dockerCmd(g.ctx, g.n, "exec", "-i", g.box, "pg_restore", "-U", "postgres", "--no-owner", "--no-acl", "--exit-on-error", "-d", staging)
		if cmd == nil {
			return errDocker
		}
		in, e := cmd.StdinPipe()
		if e != nil {
			return errDocker
		}
		report := g.diagnostics()
		cmd.Stderr = report
		if e = cmd.Start(); e != nil {
			in.Close()
			return report.finish(errDocker, e)
		}
		_, copyErr := io.Copy(in, src)
		closeErr := in.Close()
		waitErr := cmd.Wait()
		if e = report.finish(errDump, waitErr); e != nil || copyErr != nil {
			return errors.Join(errDump, copyErr, e)
		}
		if closeErr != nil || !complete() {
			return errDump
		}
		clean := g.p.Database.Clean
		if clean == "" {
			name := "projects/" + g.p.Name + ".sql"
			if _, ok := g.n.Settings().Data[name]; ok {
				clean = name
			}
		}
		if clean != "" {
			path := g.n.Data("own", "projects", strings.TrimPrefix(clean, "projects/"))
			b, e := os.ReadFile(path)
			if e != nil || len(b) == 0 {
				return errors.New("cannot read the cleanup SQL")
			}
			if _, e = g.sql(staging, string(b)); e != nil {
				return fmt.Errorf("cleanup failed. The old template is unchanged: %w", e)
			}
		}
		_, e = g.sql(staging, "ANALYZE;")
		return e
	})
}

func refresh(c *cli.Ctx, p Project, root string) error {
	from, to, n := c.Text("--from"), c.Text("--to"), c.Node
	if to == "auto" {
		choice, e := place(c, n, machine.Need{Group: "databases"})
		if e != nil {
			return e
		}
		to = choice.Machine
		c.Say("%s  %s", to, choice.Why)
	}
	if to == "" || to == "here" {
		to = n.Name
	}
	if from == "" || from == "here" {
		from = n.Name
	}
	if _, e := n.Find(to); e != nil {
		return e
	}
	if from != "production" {
		if _, e := n.Find(from); e != nil {
			return e
		}
	}
	if to == from {
		return errors.New("choose --from production or a different machine")
	}
	ctx, cancel := context.WithCancel(c)
	defer cancel()
	var reader io.ReadCloser
	path := "/db/" + p.Name
	if from == "production" || from == n.Name {
		r, w := io.Pipe()
		reader = r
		go func() {
			var e error
			if from == "production" {
				e = production(ctx, n, p, root, w)
			} else {
				e = withDB(ctx, n, p, func(g *postgres) error { return g.dump(w) })
			}
			w.CloseWithError(e)
		}()
	} else {
		res, e := n.Peer(ctx, from, "GET", path, nil, nil)
		if e != nil {
			return e
		}
		reader = &checkedDump{res.Body, res.Trailer}
	}
	defer reader.Close()
	if to == n.Name {
		if e := withDB(ctx, n, p, func(g *postgres) error { return g.load(reader, func() bool { return true }) }); e != nil {
			return e
		}
	} else {
		res, e := n.Peer(ctx, to, "POST", path, nil, reader)
		if e != nil {
			return errors.Join(errDump, e)
		}
		res.Body.Close()
	}
	c.Say("%s has a clean template on %s. Existing copies are unchanged.", p.Name, to)
	return nil
}

type checkedDump struct {
	io.ReadCloser
	trailer http.Header
}

func (r *checkedDump) Read(b []byte) (int, error) {
	n, e := r.ReadCloser.Read(b)
	if e == io.EOF && r.trailer.Get("Lynk-Complete") != "yes" {
		return n, errDump
	}
	return n, e
}
