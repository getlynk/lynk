package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// licenses collects what the authors of others' code in the program ask us to pass on: the texts of every module, on any platform.
func licenses() ([]byte, error) {
	out, err := os.ReadFile("NOTICE.md")
	if err != nil {
		return nil, err
	}
	dirs := map[string]string{}
	for _, p := range platforms {
		system, arch, _ := strings.Cut(p, "/")
		cmd := exec.Command("go", "list", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}\t{{.Dir}}{{end}}{{end}}", "./cmd/lynk")
		cmd.Env = append(os.Environ(), "GOOS="+system, "GOARCH="+arch, "CGO_ENABLED=0")
		list, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("list modules for %s: %w", p, err)
		}
		for line := range strings.Lines(string(list)) {
			if name, dir, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok {
				dirs[name] = dir
			}
		}
	}
	root, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return nil, err
	}
	dirs["The Go programming language"] = strings.TrimSpace(string(root))
	names := make([]string, 0, len(dirs))
	for name := range dirs {
		names = append(names, name)
	}
	slices.Sort(names)
	text := regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|copyright|patents)`)
	b := bytes.NewBuffer(out)
	for _, name := range names {
		files, err := os.ReadDir(dirs[name])
		if err != nil {
			return nil, err
		}
		found := false
		for _, f := range files {
			if f.IsDir() || !text.MatchString(f.Name()) || filepath.Ext(f.Name()) == ".go" {
				continue
			}
			t, err := os.ReadFile(filepath.Join(dirs[name], f.Name()))
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(b, "\n\n==== %s, %s ====\n\n%s\n", name, f.Name(), bytes.TrimSpace(t))
			found = true
		}
		if !found && name != "The Go programming language" {
			return nil, fmt.Errorf("%s has no licence text", name)
		}
	}
	return b.Bytes(), nil
}
