package project

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

func (g *postgres) checkAddresses(root string, target ...string) error {
	d := g.p.Database
	files := append(slices.Clone(g.p.Env), dbFile(g.p))
	for _, flags := range [][]string{{"--cached", "--others"}, {"--others", "--ignored"}} {
		args := append([]string{"ls-files", "-z", "--exclude-standard"}, flags...)
		out, e := git(g.ctx, root, append(args, "--", ":(glob)**/.env*", ":(glob)**/*.env", ":(glob)**/.dev.vars", ":(exclude,glob)**/node_modules/**", ":(exclude,glob)**/.venv/**")...)
		if e != nil {
			return e
		}
		files = append(files, strings.Split(out, "\x00")...)
	}
	slices.Sort(files)
	for _, file := range slices.Compact(files) {
		if !envName(file) || strings.HasSuffix(file, ".example") || strings.HasSuffix(file, ".sample") {
			continue
		}
		path := filepath.Join(root, file)
		real, e := filepath.EvalSymlinks(path)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil || real != path {
			return errPrivate
		}
		st, e := os.Stat(path)
		if e != nil || !st.Mode().IsRegular() || st.Size() > 8<<20 {
			return errPrivate
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return errPrivate
		}
		s := string(b)
		fields, e := parse(s)
		if e != nil {
			return e
		}
		for _, f := range fields {
			if !dbKey(g.p, file, f.key) && slices.Contains(d.AllowRemote, f.key) {
				continue
			}
			addr := strings.TrimSpace(value(s[f.start:f.end]))
			if f.key != d.Key && f.key != d.Source && !databaseAddress(f.key, addr) {
				continue
			}
			if len(target) == 1 && addr == g.address(target[0]) {
				continue
			}
			return fmt.Errorf("%s in %s may use a different database. Use this checkout's LYNK address or list a verified read-only key in database.allow_remote", f.key, file)
		}
	}
	return nil
}

// Recognise driver-qualified URLs, DSNs and separate connection settings.
// A partial set can be completed by a driver default or another env file.
var driver = regexp.MustCompile(`(?i)(?:postgres(?:ql)?|postgis|pg|pgsql|psycopg[0-9]*|asyncpg|pgx|cockroachdb|mysql|mariadb|oracle|sqlserver|mssql|sqlite|mongodb|jdbc|r2dbc|redshift|timescaledb)[a-z0-9+._-]*\s*:|(?:^|[;\s])(?:host|hostaddr|dbname|server|service)\s*=`)
var connectionKey = regexp.MustCompile(`(?i)(?:^|_)(?:pg|postgres(?:ql)?|db|database)_?(?:host(?:addr|name)?|port|user(?:name)?|pass(?:word)?|db|name|database|service(?:file)?|url|uri|dsn|connection(?:_string)?)$|(?:^|_)dsn$`)

func databaseAddress(key, addr string) bool {
	return driver.MatchString(addr) || connectionKey.MatchString(key)
}

// Keep originals encrypted. On removal leave any later manual edits untouched.
func (g *postgres) remember(r *record, file, s string, m map[string]string) error {
	previous := map[string][]string{}
	if r.Original != nil {
		if file != r.File {
			return errors.New("remove the existing copy before changing its env file")
		}
		if e := unseal(g.n, r.Original, &previous); e != nil {
			return e
		}
	}
	fields, e := parse(s)
	if e != nil {
		return e
	}
	if r.Applied == nil {
		r.Applied = map[string]string{}
	}
	for k, v := range m {
		var current []string
		changed := false
		for _, f := range fields {
			if f.key != k {
				continue
			}
			raw := s[f.start:f.end]
			current = append(current, raw)
			if mark(g.n, raw, k) != r.Applied[k] {
				changed = true
			}
		}
		if changed || len(current) == 0 {
			previous[k] = current
		}
		r.Applied[k] = mark(g.n, v, k)
	}
	r.File = file
	r.Original, e = seal(g.n, previous)
	if e != nil {
		return e
	}
	g.Copies[r.Name] = *r
	return g.save()
}

func (g *postgres) restore(r record) error {
	if r.Original == nil || missing(r.For) {
		return nil
	}
	if g.p.liveMain(g.ctx, g.n, r.For) {
		return errLive
	}
	done, e := lock(g.ctx, g.n, "env:"+r.For)
	if e != nil {
		return e
	}
	defer done()
	original := map[string][]string{}
	if e = unseal(g.n, r.Original, &original); e != nil {
		return e
	}
	s, _, e := readPrivate(g.ctx, r.For, r.File)
	if e != nil {
		return e
	}
	next, e := restoreFields(g, r, s, original)
	if e != nil || next == s {
		return e
	}
	return writePrivate(g.ctx, r.For, r.File, s, next)
}

func restoreFields(g *postgres, r record, s string, original map[string][]string) (string, error) {
	fields, e := parse(s)
	if e != nil {
		return "", e
	}
	for _, f := range slices.Backward(fields) {
		old := original[f.key]
		if len(old) > 0 {
			original[f.key] = old[:len(old)-1]
		}
		if r.Applied[f.key] != mark(g.n, s[f.start:f.end], f.key) {
			continue
		}
		if len(old) > 0 {
			s = s[:f.start] + old[len(old)-1] + s[f.end:]
			continue
		}
		start := strings.LastIndex(s[:f.start], "\n") + 1
		_, after, _ := strings.Cut(s[f.end:], "\n")
		s = s[:start] + after
	}
	return s, nil
}
