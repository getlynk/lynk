package site

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

// AppPort is where a site reaches LYNK, on the tailnet address of its own machine: https://HOST:8447. The gateway process
// answers there, and passes on only what a site may do. See docs/design.md, "Apps".
const AppPort = 8447

// Key is what LYNK and one site know about each other. The site shows it when it asks for something, and LYNK shows or
// signs with it when it calls the site. Every machine can work it out, so it moves with the site and needs no backup.
// It is empty until the site has a salt.
func Key(n *node.Node, s Site) string {
	if s.Salt == "" || n.Key == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(n.Key))
	mac.Write([]byte("lynk/site/key/v1\x00" + s.Name + "\x00" + s.Salt))
	return hex.EncodeToString(mac.Sum(nil))
}

// WithSalt enables the site's own key. Editing or moving the site keeps it.
func WithSalt(s Site) Site {
	if s.Salt == "" {
		s.Salt = rand.Text()
	}
	return s
}

func AppEnv(n *node.Node, s Site) string {
	key := Key(n, s)
	if key == "" {
		return ""
	}
	return "LYNK_URL=" + origin(n.Settings(), s.On, AppPort) + "\nLYNK_KEY=" + key + "\n"
}

func appFile(n *node.Node, name string) string { return n.Data("sites", name, "app.env") }

func writeAppEnv(n *node.Node, s Site) error {
	if s.On != n.Name || s.Salt == "" {
		return nil
	}
	data := AppEnv(n, s)
	if data == "" {
		return errors.New("cannot prepare the site key. Check the network key")
	}
	return node.WriteFile(appFile(n, s.Name), []byte(data))
}

// Keep this file separate from the site's shared environment and backups.
func appFiles(n *node.Node, old, next settings.Files) {
	for _, s := range All(old) {
		if s.On != n.Name || s.Salt == "" {
			continue
		}
		now, err := Get(next, s.Name)
		if err != nil || now.On != n.Name || now.Salt == "" {
			_ = os.Remove(appFile(n, s.Name))
		}
	}
	for _, s := range All(next) {
		if s.On == n.Name && s.Salt != "" {
			_ = writeAppEnv(n, s)
		}
	}
}

func appService(n *node.Node, s Site, a object) {
	files, _ := a["env_file"].([]string)
	a["env_file"] = append(files, appFile(n, s.Name))
	// Compose normalizes extra_hosts as a list (older versions use a map).
	m := n.Me()
	host := strings.TrimSuffix(m.Host, ".")
	addr := hostIP(m.Address)
	if hosts, ok := a["extra_hosts"].(object); ok {
		hosts[host] = addr
	} else {
		hosts, _ := a["extra_hosts"].([]any)
		hosts = slices.DeleteFunc(hosts, func(v any) bool {
			return strings.HasPrefix(fmt.Sprint(v), host+"=") || strings.HasPrefix(fmt.Sprint(v), host+":")
		})
		a["extra_hosts"] = append(hosts, host+"="+addr)
	}
	if env, ok := a["environment"].(object); ok {
		delete(env, "LYNK_URL")
		delete(env, "LYNK_KEY")
	}
}
