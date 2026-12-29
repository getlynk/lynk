package project

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/notify"
)

// Buffer partial lines so a value split between writes is still removed.
// Bound both the length of a line and the number kept after a failure.
type report struct {
	log        io.Writer
	tail       []string
	line       []byte
	large, pem bool
	known      []string
}

func diagnostics(ctx context.Context, p Project, root string, extra ...string) *report {
	r := &report{}
	if c, ok := ctx.(*cli.Ctx); ok {
		r.log = c.Log
	}
	for _, s := range extra {
		r.add(s)
	}
	if root == "" {
		return r
	}
	dir, e := os.OpenRoot(root)
	if e != nil {
		return r
	}
	defer dir.Close()
	files := slices.Clone(p.Env)
	if p.Database != nil {
		files = append(files, dbFile(p))
	}
	files = append(files, ".env", ".env.local")
	// This is also used when Git itself fails. Do not recurse into git().
	if _, e = dir.Stat(".git"); e == nil {
		cmd := exec.CommandContext(ctx, "git", "ls-files", "--others", "--ignored", "--exclude-standard", "-z", "--", ":(glob)**/.env", ":(glob)**/.env.local", ":(exclude,glob)**/node_modules/**", ":(exclude,glob)**/.venv/**")
		cmd.Dir = root
		cmd.Env = gitEnv()
		if b, e := cmd.Output(); e == nil {
			files = append(files, strings.Split(string(b), "\x00")...)
		}
	}
	slices.Sort(files)
	for _, file := range slices.Compact(files) {
		if !relative(file) || !envName(file) {
			continue
		}
		st, e := dir.Stat(file)
		if e != nil || !st.Mode().IsRegular() || st.Size() > 8<<20 {
			continue
		}
		b, e := dir.ReadFile(file)
		if e != nil {
			continue
		}
		m, e := values(string(b))
		if e != nil {
			r.large = true
			r.pem = true
			continue
		}
		for _, raw := range m {
			r.add(raw)
			r.add(value(raw))
		}
	}
	slices.SortFunc(r.known, func(a, b string) int { return len(b) - len(a) })
	return r
}
func (r *report) add(s string) {
	for line := range strings.SplitSeq(s, "\n") {
		if redactValue(line) {
			r.known = append(r.known, line)
		}
	}
	if strings.Contains(s, "://") {
		if u, e := url.Parse(s); e == nil && u.User != nil {
			if password, ok := u.User.Password(); ok && password != "" {
				r.known = append(r.known, password)
			}
		}
	}
}

func (r *report) Write(b []byte) (int, error) {
	size := len(b)
	for len(b) > 0 {
		line, rest, end := bytes.Cut(b, []byte("\n"))
		if len(line)+len(r.line) > 8192 {
			r.large = true
		} else if !r.large {
			r.line = append(r.line, line...)
		}
		if end {
			r.flush()
		}
		b = rest
	}
	return size, nil
}
func (r *report) flush() {
	line := ansi.ReplaceAllString(strings.TrimSuffix(string(r.line), "\r"), "")
	if strings.Contains(line, "-----BEGIN ") && strings.Contains(line, "PRIVATE KEY") {
		r.pem = true
	}
	end := strings.Contains(line, "-----END ") && strings.Contains(line, "PRIVATE KEY")
	if r.large || r.pem || strings.Contains(line, "DETAIL:") || strings.Contains(line, "CONTEXT:") || strings.Contains(line, "Command was:") {
		line = "[redacted]"
	} else {
		for _, v := range r.known {
			line = strings.ReplaceAll(line, v, "[redacted]")
		}
		line = notify.Redact(line)
	}
	if end {
		r.pem = false
	}
	r.large = false
	r.line = r.line[:0]
	if r.log != nil {
		fmt.Fprintln(r.log, line)
	}
	r.tail = append(r.tail, line)
	if len(r.tail) > 20 {
		r.tail = r.tail[1:]
	}
}
func (r *report) finish(what, errorFromCommand error) error {
	if len(r.line) > 0 || r.large {
		r.flush()
	}
	if errorFromCommand == nil {
		return nil
	}
	if len(r.tail) == 0 {
		_, _ = r.Write([]byte(errorFromCommand.Error() + "\n"))
	}
	return fmt.Errorf("%w\n%s", what, strings.Join(r.tail, "\n"))
}
func (r *report) run(cmd *exec.Cmd, what error) error {
	if cmd.Stdout == nil {
		cmd.Stdout = r
	}
	cmd.Stderr = r
	return r.finish(what, cmd.Run())
}
func (r *report) failure(what, err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		_, _ = r.Write(exit.Stderr)
	}
	return r.finish(what, err)
}

var ansi = regexp.MustCompile("\x1b" + `\[[0-?]*[ -/]*[@-~]`)
var logAssignment = regexp.MustCompile(`(^|\s)(export\s+)?[A-Z_][A-Z0-9_]*\s*=`)

func redactValue(line string) bool {
	if len(line) < 4 {
		return false
	}
	switch strings.ToLower(line) {
	case "true", "false", "null", "none", "error", "production", "development", "test", "debug", "info", "warn", "localhost", "127.0.0.1":
		return false
	}
	return true
}
