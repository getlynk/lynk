package machine

import (
	"context"
	"errors"
	"fmt"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/skills"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func instructions(n *node.Node) string {
	f := n.Settings()
	var b strings.Builder
	b.WriteString("# LYNK\n\nRun `lynk` to see commands. Run `lynk project ready` before the first install, test or server in a checkout and after changing branches. Use `lynk artifact publish` to share a file, `lynk site publish` for a running site, `lynk cron add` for a schedule and `lynk runner add` for GitHub Actions on these machines. Use `lynk machine list` for availability and `lynk disk show NAME` for disk use. Preview cleanup with `lynk disk clean --dry-run --on NAME`.\n\n")
	b.WriteString("With `--json`, `next` names the command that comes next. Never run one with `ask: true` without asking the person.\n\n")
	for _, m := range f.Machines() {
		fmt.Fprintf(&b, "- %s — %s\n", m.Name, m.About)
	}
	fmt.Fprintf(&b, "\n%s\n\n## This machine: %s\n\n%s\n", strings.TrimSpace(f.Data["agents/AGENTS.md"]), n.Name, strings.TrimSpace(f.Data["agents/"+n.Name+".md"]))
	return b.String()
}
func agents(ctx context.Context, n *node.Node, check, replace bool) error {
	var problems []error
	write := func(path string, data []byte) error {
		if b, e := os.ReadFile(path); e == nil && string(b) == string(data) {
			return nil
		}
		if check {
			return fmt.Errorf("%s needs updating", path)
		}
		return node.WriteFile(path, data)
	}
	path := n.Config("AGENTS.md")
	if e := write(path, []byte(instructions(n))); e != nil {
		return e
	}
	links := map[string]string{}
	for _, p := range []string{".claude/CLAUDE.md", ".codex/AGENTS.md", ".gemini/GEMINI.md"} {
		links[filepath.Join(n.Home, p)] = path
	}
	own := n.Data("own")
	builtin := n.Data("product/skills")
	if e := fs.WalkDir(skills.Files, ".", func(p string, d fs.DirEntry, e error) error {
		if e != nil || d.IsDir() {
			return e
		}
		b, e := skills.Files.ReadFile(p)
		if e != nil {
			return e
		}
		return write(filepath.Join(builtin, p), b)
	}); e != nil {
		return e
	}
	roots := []string{filepath.Dir(builtin), own}
	for name, repo := range n.Settings().Network().Extensions {
		if settings.GoodName(name) != nil || repo == "" || strings.HasPrefix(repo, "-") {
			return errors.New("invalid extension name or repository")
		}
		dir := n.Data("extensions", name)
		if !check {
			if e := os.MkdirAll(n.Data("extensions"), 0700); e != nil {
				return e
			}
			args := []string{"clone", "--depth=1", "--", repo, dir}
			if _, e := os.Stat(dir); e == nil {
				origin, ok := probe(ctx, "git", "-C", dir, "remote", "get-url", "origin")
				if !ok || origin != repo {
					return fmt.Errorf("check the origin of extension %s", name)
				}
				args = []string{"-C", dir, "pull", "--ff-only"}
			}
			cmd := exec.CommandContext(ctx, "git", args...)
			cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
			if cmd.Run() != nil {
				problems = append(problems, fmt.Errorf("could not update extension %s", name))
			}
		} else if _, e := os.Stat(dir); e != nil {
			return e
		}
		roots = append(roots, dir)
	}
	for _, root := range roots {
		for _, kind := range []string{"bin", "skills"} {
			entries, _ := os.ReadDir(filepath.Join(root, kind))
			for _, entry := range entries {
				src := filepath.Join(root, kind, entry.Name())
				dirs := []string{".local/bin"}
				if kind == "skills" {
					if _, e := os.Stat(filepath.Join(src, "SKILL.md")); e != nil {
						continue
					}
					dirs = []string{".agents/skills", ".claude/skills", ".gemini/skills", ".gemini/config/skills"}
				} else if entry.IsDir() || entry.Name() == "lynk" {
					continue
				}
				for _, dir := range dirs {
					links[filepath.Join(n.Home, dir, entry.Name())] = src
				}
			}
		}
	}
	var old map[string]string
	readJSON(n.Data("agent-links.json"), &old)
	for dst, src := range links {
		prev, e := os.Readlink(dst)
		if e == nil && prev == src {
			continue
		}
		if check {
			problems = append(problems, fmt.Errorf("check %s", dst))
			continue
		}
		if _, e = os.Lstat(dst); e == nil {
			if prev != "" && old[dst] == prev {
				e = os.Remove(dst)
			} else if replace && src == path {
				backup := n.Data("before-agents", time.Now().Format("20060102-150405.000000000"), filepath.Base(dst))
				if e = os.MkdirAll(filepath.Dir(backup), 0700); e == nil {
					e = os.Rename(dst, backup)
				}
			} else {
				problems = append(problems, fmt.Errorf("left your %s alone", dst))
				delete(links, dst)
				continue
			}
			if e != nil {
				return e
			}
		}
		if e = os.MkdirAll(filepath.Dir(dst), 0700); e != nil {
			return e
		}
		if e = os.Symlink(src, dst); e != nil {
			return e
		}
	}
	if !check {
		if e := unlink(old, links); e != nil {
			return e
		}
		if e := node.WriteJSON(n.Data("agent-links.json"), links); e != nil {
			return e
		}
	}
	return errors.Join(problems...)
}
func unlink(old, next map[string]string) error {
	for p, src := range old {
		if next[p] == "" {
			if target, e := os.Readlink(p); e == nil && target == src {
				if e = os.Remove(p); e != nil {
					return e
				}
			}
		}
	}
	return nil
}

func agentChange(old, next settings.Files) bool {
	if !maps.Equal(old.Network().Extensions, next.Network().Extensions) {
		return true
	}
	relevant := func(f settings.Files) map[string]string {
		out := map[string]string{}
		for p, v := range f.Data {
			dir, _, _ := strings.Cut(p, "/")
			switch dir {
			case "machines", "agents", "skills", "bin":
				out[p] = v
			}
		}
		return out
	}
	return !maps.Equal(relevant(old), relevant(next))
}

func restoreAgents(n *node.Node) error {
	for _, p := range []string{".claude/CLAUDE.md", ".codex/AGENTS.md", ".gemini/GEMINI.md"} {
		dest := filepath.Join(n.Home, p)
		if _, e := os.Lstat(dest); !os.IsNotExist(e) {
			continue
		}
		backups, e := filepath.Glob(n.Data("before-agents", "*", filepath.Base(p)))
		if e != nil {
			return e
		}
		if len(backups) > 0 {
			if e = os.MkdirAll(filepath.Dir(dest), 0700); e != nil {
				return e
			}
			if e = os.Rename(backups[len(backups)-1], dest); e != nil {
				return e
			}
		}
	}
	return nil
}
