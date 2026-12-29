package main

import (
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/skills"
)

func TestGuideCommands(t *testing.T) {
	table := commands()
	flag := regexp.MustCompile(`--[a-z][a-z0-9-]*`)
	end := regexp.MustCompile(`(?:^|\s)(?:--|\||&&|#)(?:\s|$)|;`)
	check := func(file, noun, verbs, args string) {
		for verb := range strings.SplitSeq(verbs, "|") {
			name := noun + " " + verb
			cmd := table.Find(noun, verb)
			if cmd == nil || cmd.Hidden {
				t.Errorf("%s: no public command lynk %s", file, name)
				continue
			}
			args = end.Split(args, 2)[0]
			for _, opt := range flag.FindAllString(args, -1) {
				if opt == "--help" || opt == "--json" || opt == "--on" && cmd.On {
					continue
				}
				if !slices.ContainsFunc(cmd.Args, func(a cli.Arg) bool { return a.Name == opt }) {
					t.Errorf("%s: lynk %s has no %s", file, name, opt)
				}
			}
		}
	}
	inline := regexp.MustCompile("`([^`]+)`")
	line := regexp.MustCompile(`\blynk[ \t]+([a-z][a-z0-9-]*)[ \t]+([a-z][a-z0-9-]*(?:\|[a-z][a-z0-9-]*)*)\b`)
	row := regexp.MustCompile(`^\| ([a-z]+)( \(on\))? \| `)
	verbs := regexp.MustCompile(`^[a-z-]+( [a-z-]+)+$`)
	// Literal commands in the page. Leave computed names and arguments to the page tests.
	js := regexp.MustCompile(`(?:order\(|argv:\s*\[|run\([^,\n]+,\s*\[)\s*'([a-z]+)',\s*'([a-z-]+)'([^\]\)]*)`)
	read := func(root fs.FS, file string) {
		b, err := fs.ReadFile(root, file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(file, ".js") {
			for _, m := range js.FindAllStringSubmatch(string(b), -1) {
				check(file, m[1], m[2], m[3])
			}
			return
		}
		block, commands := false, false
		for l := range strings.SplitSeq(strings.ReplaceAll(string(b), "\\\n", " "), "\n") {
			if strings.HasPrefix(l, "## ") {
				commands = file == "docs/design.md" && l == "## Commands"
			}
			if strings.HasPrefix(strings.TrimSpace(l), "```") {
				block = !block
				continue
			}
			if r := row.FindStringSubmatch(l); commands && r != nil {
				usage, _, _ := strings.Cut(l, "; hidden:")
				for _, m := range inline.FindAllStringSubmatch(usage, -1) {
					v := strings.ReplaceAll(m[1], `\|`, "|")
					v = strings.ReplaceAll(v, " | ", "|")
					if verbs.MatchString(v) && !strings.Contains(v, "--") {
						check(file, r[1], strings.ReplaceAll(v, " ", "|"), "")
					} else if strings.HasPrefix(v, "--") {
						for _, c := range table {
							if c.Noun == r[1] && !c.Hidden {
								check(file, r[1], c.Verb, v)
							}
						}
					} else {
						verb, _, _ := strings.Cut(v, " ")
						if r[2] != "" || strings.Contains(v, "(on)") {
							v += " --on"
						}
						check(file, r[1], verb, v)
					}
				}
				continue
			}
			spans := inline.FindAllStringSubmatch(l, -1)
			if block {
				spans = [][]string{{"", l}}
			}
			for _, span := range spans {
				for _, m := range line.FindAllStringSubmatchIndex(span[1], -1) {
					check(file, span[1][m[2]:m[3]], span[1][m[4]:m[5]], span[1][m[1]:])
				}
			}
		}
	}
	repo := os.DirFS("../..")
	for _, pattern := range []string{"docs/*.md", "README.md", "internal/machine/agents.go", "web/*.js"} {
		files, err := fs.Glob(repo, pattern)
		if err != nil || len(files) == 0 {
			t.Fatalf("cannot find %s: %v", pattern, err)
		}
		for _, file := range files {
			read(repo, file)
		}
	}
	if err := fs.WalkDir(skills.Files, ".", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			read(skills.Files, path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
