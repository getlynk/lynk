// Package node is this machine as a member of the network: who it is, where its files are, how it reaches the others,
// and the daemon that the modules hook into.
package node

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/getlynk/lynk/internal/settings"
)

// Version and PublicKey are set when a release is built. The key (ed25519, base64) checks the signature of the next one.
var Version, PublicKey = "dev", ""

const Port = "8940" // where daemons listen, on the tailnet address and on loopback

// Identity is node.json, which only this machine's user can read.
type Identity struct {
	Name  string `json:"name"`
	Hub   string `json:"hub"`   // address of the hub, HOST:PORT
	Key   string `json:"key"`   // the network key: whoever has it is one of our machines
	Vault string `json:"vault"` // the network's age identity, which opens the shared keys
}

// Node is what commands and modules work with.
type Node struct {
	Identity
	Home string // the user's home folder, or LYNK_HOME in a test

	mu       sync.RWMutex
	files    settings.Files
	adopting sync.Mutex
	onChange []func(old, new settings.Files)
}

var ErrNotSetUp = errors.New("LYNK is not set up on this machine. Start with: lynk machine setup")

// Open reads who this machine is and the settings as they were last seen. Without an identity it returns a node that can
// only be set up, and ErrNotSetUp.
func Open() (*Node, error) {
	home := os.Getenv("LYNK_HOME")
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return nil, err
		}
	}
	return OpenAt(home)
}

// Real is a folder without links in its path. Some systems keep homes behind one, such as /home to /var/home, while Git and
// others name the real folder. Checks that compare paths need one spelling.
func Real(dir string) string {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real
	}
	return dir
}

// OpenAt is Open for a home folder that is given.
func OpenAt(home string) (*Node, error) {
	n := &Node{Home: Real(home)}
	b, err := os.ReadFile(n.Config("node.json"))
	if errors.Is(err, os.ErrNotExist) {
		return n, ErrNotSetUp
	} else if err != nil {
		return n, err
	}
	if err := json.Unmarshal(b, &n.Identity); err != nil {
		return n, fmt.Errorf("%s can't be read: %w", n.Config("node.json"), err)
	}
	if b, err := os.ReadFile(n.Data("settings.json")); err == nil {
		if err := json.Unmarshal(b, &n.files); err != nil {
			return n, fmt.Errorf("%s can't be read: %w", n.Data("settings.json"), err)
		}
	}
	return n, nil
}

// Config, Data and State are paths under the three folders of LYNK: what it is, what it keeps, and what it can lose.
func (n *Node) Config(p ...string) string { return n.at(".config/lynk", p) }
func (n *Node) Data(p ...string) string   { return n.at(".local/share/lynk", p) }
func (n *Node) State(p ...string) string  { return n.at(".local/state/lynk", p) }
func (n *Node) at(base string, p []string) string {
	return filepath.Join(append([]string{n.Home, base}, p...)...)
}

// Become saves a new identity: at setup, when joining, or when the hub moves.
func (n *Node) Become(id Identity) error {
	n.Identity = id
	return WriteJSON(n.Config("node.json"), id)
}

// NewKey makes a network key.
func NewKey() string {
	b := make([]byte, 32)
	rand.Read(b)
	return "lynk_" + base64.RawURLEncoding.EncodeToString(b)
}

func (n *Node) Settings() settings.Files {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.files
}

func (n *Node) IsHub() bool { return n.Name != "" && n.Settings().Network().Hub == n.Name }

// Me is this machine's own entry.
func (n *Node) Me() settings.Machine { m, _ := n.Settings().Machine(n.Name); return m }

// OnChange is called after new settings arrived, also once at the start of the daemon.
func (n *Node) OnChange(f func(old, new settings.Files)) { n.onChange = append(n.onChange, f) }

// adopt takes over new settings: first on disk, where commands and crons read them, then for this process and its modules.
// When the disk refuses, nothing has changed and the next try starts over.
func (n *Node) adopt(f settings.Files) error {
	n.adopting.Lock()
	defer n.adopting.Unlock()
	old := n.Settings()
	if f.Rev == old.Rev {
		return nil
	}
	if err := errors.Join(n.unpack(f), WriteJSON(n.Data("settings.json"), f)); err != nil {
		return err
	}
	n.mu.Lock()
	n.files = f
	n.mu.Unlock()
	for _, call := range n.onChange {
		call(old, f)
	}
	return nil
}

// Repo is the original of the settings. Only the hub has it.
func (n *Node) Repo() (*settings.Repo, error) {
	if !n.IsHub() {
		return nil, fmt.Errorf("the settings are on the hub, %s", n.Settings().Network().Hub)
	}
	return &settings.Repo{Dir: n.Data("settings")}, nil
}

// Save changes settings, wherever this runs. Edit gets the files as they are and returns the ones to replace; an empty text
// removes a file. If somebody else changes something meanwhile, it is asked again.
func (n *Node) Save(ctx context.Context, by, why string, edit func(settings.Files) (map[string]string, error)) (settings.Files, error) {
	var last error
	for range 4 {
		now, err := n.Newest(ctx)
		if err != nil {
			return now, err
		}
		files, err := edit(now)
		if err != nil || len(files) == 0 {
			return now, err
		}
		for p, text := range files {
			if field := now.Newer(p); field != "" && text != "" {
				return now, Fix("update_needed", fmt.Sprintf("%s has %q, which this LYNK is too old for", p, field), "lynk admin update", true)
			}
		}
		if by == "" {
			by = n.Name
		}
		next, err := n.SaveFrom(ctx, settings.Change{Base: now.Rev, Files: files, By: by, Why: why})
		var conflict *settings.Conflict
		if !errors.As(err, &conflict) {
			return next, err
		}
		last = err
	}
	return n.Settings(), last
}

// Unlock releases the lock before closing f. A child between fork and exec
// may still have a copy of the descriptor, keeping the lock alive.
func Unlock(f *os.File) {
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	f.Close()
}

// WriteFile writes a file as a whole and in one step, readable only by the user.
func WriteFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func WriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return WriteFile(path, append(b, '\n'))
}

// Find says which machine is meant, and names them all if there is none such.
func (n *Node) Find(name string) (settings.Machine, error) {
	f := n.Settings()
	if !slices.Contains(f.Names("machines"), name) {
		return settings.Machine{}, fmt.Errorf("there is no machine %q. There are: %s", name, strings.Join(f.Names("machines"), ", "))
	}
	return f.Machine(name)
}
