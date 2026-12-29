//go:build linux

// The program standin plays what a test can't have for real, each under the name it is called by:
//
//	internet    github.com (releases of LYNK), tailscale.com, t3.codes and Tailscale's coordination server, with a CA of the test
//	tailscaled  the daemon: an address on this machine, routes to the others, and its local API
//	tailscale   the command
//	t3          T3 Code: its command, its server and its database, as far as LYNK uses them
//
// Addresses, permissions, answers and errors are like the real ones; there is no encryption and no agent.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	args := os.Args[1:]
	switch filepath.Base(os.Args[0]) {
	case "tailscaled":
		must(tailscaled())
	case "tailscale":
		os.Exit(tailscale(args))
	case "t3":
		os.Exit(t3(args))
	default:
		must(internet())
	}
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func fail(format string, a ...any) int { fmt.Fprintf(os.Stderr, format+"\n", a...); return 1 }

// call sends JSON and reads JSON.
func call(c *http.Client, url string, in, out any) error {
	b, _ := json.Marshal(in)
	res, err := c.Post(url, "application/json", strings.NewReader(string(b)))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	text, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		return fmt.Errorf("%s", strings.TrimSpace(string(text)))
	}
	return json.Unmarshal(text, out)
}
func reply(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
func load(path string, v any) bool {
	b, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(b, v) == nil
}
func save(path string, v any) error {
	b, _ := json.Marshal(v)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path+".new", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}
