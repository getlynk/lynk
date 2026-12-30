package node

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/settings"
)

// Call is a command for another machine.
type Call struct {
	Argv []string `json:"argv"`
	Dir  string   `json:"dir,omitempty"` // under the home folder
	By   string   `json:"by,omitempty"`
}

// Failed is what the other daemon answered instead of doing it.
type Failed struct {
	Problem *Problem `json:"-"`
	Status  int
	Text    string
	Diff    *settings.Conflict `json:"-"`
}

func (f *Failed) Error() string { return f.Text }

func (f *Failed) Unwrap() error {
	if f.Problem != nil {
		return f.Problem
	}
	return nil
}

var ErrAway = errors.New("it does not answer. It may be asleep or off")

var errOff = errors.New("LYNK is not running on this machine. Look what is wrong with: lynk machine doctor")

// CloseIdle closes pooled peer connections so shutting down daemons do not wait on keep-alive sockets.
func CloseIdle() { client.CloseIdleConnections() }

var client = &http.Client{Transport: &http.Transport{
	DialContext:         (&net.Dialer{Timeout: 4 * time.Second, KeepAlive: 15 * time.Second}).DialContext,
	MaxIdleConnsPerHost: 4,
	IdleConnTimeout:     time.Minute,
}}

// Peer sends one request to the daemon of a machine: a name, or HOST:PORT before there are settings. The caller closes the body.
func (n *Node) Peer(ctx context.Context, machine, method, path string, header http.Header, body io.Reader) (*http.Response, error) {
	at := machine
	if !strings.Contains(at, ":") {
		m, err := n.Find(machine)
		if err != nil {
			return nil, err
		}
		if at = m.Address; machine == n.Name {
			at = localAddress(m.Address)
		}
	}
	if _, _, err := net.SplitHostPort(at); err != nil {
		at = net.JoinHostPort(at, Port)
	}
	r, err := http.NewRequestWithContext(ctx, method, "http://"+at+path, body)
	if err != nil {
		return nil, err
	}
	if header != nil {
		r.Header = header
	}
	r.Header.Set("Authorization", "Bearer "+n.Key)
	r.Header.Set("X-Lynk", "1")
	r.Header.Set("X-Lynk-From", n.Name)
	answer, err := client.Do(r)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Uploads stream from a pipe. A read failure belongs to the local
		// source, even when the destination happens to be the hub.
		var local *os.PathError
		var problem *Problem
		if errors.As(err, &local) || errors.As(err, &problem) {
			return nil, errors.Unwrap(err)
		}
		if at == localAddress(n.Me().Address) {
			return nil, errOff
		}
		if machine == n.Settings().Network().Hub || at == n.hubAt() {
			return nil, &Problem{Code: "hub_away", Text: fmt.Sprintf("the hub %s: %s (%v)", n.Settings().Network().Hub, ErrAway, errors.Unwrap(err)), Err: ErrAway, Later: true, Next: []Next{{Command: "lynk machine list"}}}
		}
		return nil, fmt.Errorf("%s: %w (%v)", machine, ErrAway, errors.Unwrap(err))
	}
	if answer.StatusCode/100 != 2 {
		defer answer.Body.Close()
		text, _ := io.ReadAll(io.LimitReader(answer.Body, 1<<20))
		f := &Failed{Status: answer.StatusCode, Text: strings.TrimSpace(string(text))}
		var p Problem
		if json.Unmarshal([]byte(answer.Header.Get("X-Lynk-Problem")), &p) == nil && p.Code != "" {
			p.Text = f.Text
			f.Problem = &p
		} else if f.Text == ErrPaused.Error() {
			f.Problem = Explain(ErrPaused)
		}
		if answer.StatusCode == http.StatusConflict {
			var c settings.Conflict
			if json.Unmarshal(text, &c) == nil && len(c.Paths) > 0 {
				return nil, &c
			}
		}
		return nil, f
	}
	return answer, nil
}

// JSON asks a daemon something and reads the answer into out.
func (n *Node) JSON(ctx context.Context, machine, method, path string, in, out any) error {
	var body io.Reader
	h := http.Header{}
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
		h.Set("Content-Type", "application/json")
	}
	answer, err := n.Peer(ctx, machine, method, path, h, body)
	if err != nil {
		return err
	}
	defer answer.Body.Close()
	if out == nil {
		return nil
	}
	return json.NewDecoder(answer.Body).Decode(out)
}

// frames carry what a command prints: a kind, a length and the bytes.
const (
	frameOut  = 1
	frameErr  = 2
	frameExit = 3
)

func writeFrame(w io.Writer, kind byte, b []byte) error {
	head := make([]byte, 5, 5+len(b))
	head[0] = kind
	binary.BigEndian.PutUint32(head[1:], uint32(len(b)))
	_, err := w.Write(append(head, b...))
	return err
}

// Run has a machine run a `lynk` command. What it prints arrives as it is printed. The error is about reaching it; what the
// command itself says is its exit code. When ctx ends, the command is stopped there too.
func (n *Node) Run(ctx context.Context, machine string, c Call, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return 1, err
	}
	h := http.Header{"X-Lynk-Call": {string(b)}}
	if stdin == nil {
		stdin = http.NoBody
	}
	answer, err := n.Peer(ctx, machine, http.MethodPost, "/run", h, stdin)
	if err != nil {
		return 1, err
	}
	defer answer.Body.Close()
	head := make([]byte, 5)
	for {
		if _, err := io.ReadFull(answer.Body, head); err != nil {
			return 1, fmt.Errorf("the connection to %s broke while it was working, so look there before you repeat it", machine)
		}
		size := int64(binary.BigEndian.Uint32(head[1:]))
		switch head[0] {
		case frameOut:
			_, err = io.CopyN(stdout, answer.Body, size)
		case frameErr:
			_, err = io.CopyN(stderr, answer.Body, size)
		case frameExit:
			code := make([]byte, size)
			if _, err := io.ReadFull(answer.Body, code); err != nil {
				return 1, err
			}
			return strconv.Atoi(string(code))
		}
		if err != nil {
			return 1, err
		}
	}
}

// Newest gives the settings as the hub has them now.
func (n *Node) Newest(ctx context.Context) (settings.Files, error) {
	if n.IsHub() {
		r, err := n.Repo()
		if err != nil {
			return settings.Files{}, err
		}
		return r.Load(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var f settings.Files
	err := n.JSON(ctx, n.hubAt(), http.MethodGet, "/settings", nil, &f)
	if errors.Is(err, ErrAway) {
		err = fmt.Errorf("the hub has the settings, and %w. What is set up already keeps running", err)
	}
	return f, err
}

// SaveFrom saves a change that names the revision it was made from.
func (n *Node) SaveFrom(ctx context.Context, c settings.Change) (settings.Files, error) {
	var f settings.Files
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	// Always through the daemon, also on the hub itself: it tells the others.
	err := n.JSON(ctx, n.hubAt(), http.MethodPut, "/settings", c, &f)
	return f, err
}

func (n *Node) hubAt() string {
	if n.IsHub() {
		return localAddress(n.Me().Address)
	}
	if m, err := n.Settings().Machine(n.Settings().Network().Hub); err == nil && m.Address != "" {
		return withPort(m.Address)
	}
	return withPort(n.Hub)
}

func withPort(at string) string {
	if _, _, err := net.SplitHostPort(at); err != nil {
		return net.JoinHostPort(at, Port)
	}
	return at
}

// localAddress reaches this machine's own daemon also while Tailscale is off. Tests give each machine a port of its own.
func localAddress(address string) string {
	if _, port, err := net.SplitHostPort(address); err == nil {
		return net.JoinHostPort("127.0.0.1", port)
	}
	return net.JoinHostPort("127.0.0.1", Port)
}

// FromHome is a folder as other machines know it: relative to the home folder. False if it is not in there.
func (n *Node) FromHome(dir string) (string, bool) {
	rel, err := filepath.Rel(n.Home, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return rel, true
}

// Program is this very program, for starting a command in a process of its own.
func Program() string {
	if p := os.Getenv("LYNK_PROGRAM"); p != "" {
		return p
	}
	p, err := os.Executable()
	if err != nil {
		return "lynk"
	}
	return p
}

// Env is the environment for a `lynk` command that this process starts itself.
func (n *Node) Env() []string {
	env := os.Environ()
	if own, _ := os.UserHomeDir(); n.Home != own {
		env = append(env, "LYNK_HOME="+n.Home)
	}
	return env
}
