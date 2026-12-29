package project

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"golang.org/x/term"
)

func mark(n *node.Node, raw, key string) string {
	if key != "" {
		raw = value(raw)
	}
	h := hmac.New(sha256.New, []byte(n.Vault))
	h.Write([]byte(raw))
	return hex.EncodeToString(h.Sum(nil))
}

func marks(n *node.Node, root string) (string, map[string]string, error) {
	path := n.State("env", digest([]byte(root))+".json")
	out := map[string]string{}
	b, e := os.ReadFile(path)
	if os.IsNotExist(e) {
		return path, out, nil
	}
	if e != nil || json.Unmarshal(b, &out) != nil || out == nil {
		return "", nil, errors.New("cannot read the previous env sync state")
	}
	return path, out, nil
}

func readPrivate(ctx context.Context, root, file string) (string, bool, error) {
	if !private(ctx, root, file) {
		return "", false, errPrivate
	}
	b, e := os.ReadFile(filepath.Join(root, file))
	if os.IsNotExist(e) {
		return "", false, nil
	}
	if e != nil || len(b) > 8<<20 {
		return "", false, errors.New("cannot read a private file under 8 MB")
	}
	return string(b), true, nil
}

func writePrivate(ctx context.Context, root, file, old, text string) error {
	now, _, e := readPrivate(ctx, root, file)
	if e != nil {
		return e
	}
	if now != old {
		return errConflict
	}
	path := filepath.Join(root, file)
	if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	tmp, e := privateTemp(ctx, root, path)
	if e != nil {
		return e
	}
	defer os.Remove(tmp.Name())
	_, e = tmp.WriteString(text)
	if err := errors.Join(e, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	now, _, e = readPrivate(ctx, root, file)
	if e != nil || now != old {
		return errConflict
	}
	return os.Rename(tmp.Name(), path)
}

func privateTemp(ctx context.Context, root, path string) (*os.File, error) {
	tmp, e := os.CreateTemp(filepath.Dir(path), ".env.lynk-*")
	if e != nil {
		return nil, e
	}
	rel, _ := filepath.Rel(root, tmp.Name())
	if private(ctx, root, rel) {
		return tmp, nil
	}
	tmp.Close()
	os.Remove(tmp.Name())
	dir, err := git(ctx, root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, errPrivate
	}
	return os.CreateTemp(dir, "lynk-env-*")
}

func label(id string) string {
	f, k, _ := strings.Cut(id, "\x00")
	if k == "" {
		return f
	}
	return f + ":" + k
}

// dbKey says whether a checkout has a value of its own for this key. In another
// file a key that follows the database is an ordinary one, but the database never is.
func dbKey(p Project, file, key string) bool {
	if p.Database == nil || key == "" {
		return false
	}
	_, ok := p.Database.Also[key]
	return key == p.Database.Key || ok && (file == "" || file == dbFile(p))
}

func envFiles(ctx context.Context, p Project, root string, v book) []string {
	if len(p.Env) > 0 {
		return p.Env
	}
	files := map[string]bool{".env": true, ".env.local": true}
	for id := range v.Items {
		f, k, _ := strings.Cut(id, "\x00")
		if k != "" {
			files[f] = true
		}
	}
	s, _ := git(ctx, root, "-c", "core.quotePath=false", "ls-files", "--others", "--ignored", "--exclude-standard", "-z", "--", ":(glob)**/.env", ":(glob)**/.env.local", ":(exclude,glob)**/node_modules/**", ":(exclude,glob)**/.venv/**")
	for f := range strings.SplitSeq(s, "\x00") {
		if f != "" {
			files[f] = true
		}
	}
	return slices.Sorted(maps.Keys(files))
}

func choose(ctx context.Context, p Project, root string, v book, file, key string) (string, error) {
	if file == "" && secretFile.MatchString(key) {
		file, key = key, ""
	}
	if key != "" && (!validKey.MatchString(key) || unsafeKey.MatchString(key) || dbKey(p, file, key)) {
		return "", errors.New("use a shareable key name or a secret file path")
	}
	if file == "" {
		for _, f := range envFiles(ctx, p, root, v) {
			_, known := v.Items[f+"\x00"+key]
			s, _, _ := readPrivate(ctx, root, f)
			m, _ := values(s)
			_, has := m[key]
			if has || known || len(v.Conflicts[f+"\x00"+key]) > 0 {
				if file != "" {
					return "", errors.New("the key occurs in more than one file. Use --file")
				}
				file = f
			}
		}
		if file == "" {
			file = ".env"
			if len(p.Env) > 0 {
				file = p.Env[0]
			}
		}
	}
	if !validItem(file, key) || key != "" && len(p.Env) > 0 && !slices.Contains(p.Env, file) {
		return "", errors.New("check the key name and file in the project settings")
	}
	return file + "\x00" + key, nil
}

func deliver(ctx context.Context, n *node.Node, p Project, root string, v book, only string, take map[string]bool, force, preview bool) (EnvState, error) {
	var state EnvState
	if len(v.Items) == 0 {
		return state, nil
	}
	done, e := lock(ctx, n, "env:"+root)
	if e != nil {
		return state, e
	}
	defer done()
	path, seen, e := marks(n, root)
	if e != nil {
		return state, e
	}
	before := maps.Clone(seen)
	byFile := map[string][]string{}
	for id, item := range v.Items {
		file, key, _ := strings.Cut(id, "\x00")
		if item.Mode != "" || only != "" && file != only || dbKey(p, file, key) || len(take) > 0 && !take[id] || key != "" && len(p.Env) > 0 && !slices.Contains(p.Env, file) {
			continue
		}
		byFile[file] = append(byFile[file], key)
	}
	busy := false
	checked := false
	var errs []error
	for _, file := range slices.Sorted(maps.Keys(byFile)) {
		text, exists, e := readPrivate(ctx, root, file)
		if e != nil {
			errs = append(errs, fmt.Errorf("%s: %w", file, e))
			continue
		}
		if !exists {
			for id := range seen {
				if strings.HasPrefix(id, file+"\x00") {
					delete(seen, id)
				}
			}
		}
		current := map[string]string{}
		if envName(file) {
			current, e = values(text)
			if e != nil {
				errs = append(errs, e)
				continue
			}
		} else if exists {
			current[""] = text
		}
		changes := map[string]string{}
		slices.Sort(byFile[file])
		for _, key := range byFile[file] {
			id := file + "\x00" + key
			item := v.Items[id]
			raw := string(item.Raw)
			want := mark(n, raw, key)
			old, has := current[key]
			was := mark(n, old, key)
			state.Shared++
			if has && was == want {
				seen[id] = want
				continue
			}
			if !take[id] && ((has && seen[id] != was && !(key != "" && value(old) != "" && placeholder.MatchString(value(old)) && seen[id] == "")) || !has && seen[id] != "") {
				if has {
					state.Differs = append(state.Differs, label(id))
				} else {
					state.Missing = append(state.Missing, label(id))
				}
				continue
			}
			if has && !checked && !force {
				busy = inUse(ctx, root)
				checked = true
			}
			if has && busy {
				state.Waiting = append(state.Waiting, label(id))
				continue
			}
			if preview {
				if has {
					state.Differs = append(state.Differs, label(id))
				} else {
					state.Missing = append(state.Missing, label(id))
				}
				continue
			}
			changes[key] = raw
		}
		if len(changes) == 0 {
			continue
		}
		next, whole := changes[""]
		if !whole {
			next, e = update(text, changes)
		}
		if e == nil {
			e = writePrivate(ctx, root, file, text, next)
		}
		if e != nil {
			errs = append(errs, e)
			continue
		}
		for k, raw := range changes {
			seen[file+"\x00"+k] = mark(n, raw, k)
		}
	}
	if !preview && !maps.Equal(before, seen) {
		errs = append(errs, node.WriteJSON(path, seen))
	}
	return state, errors.Join(errs...)
}

func reportEnv(c *cli.Ctx, s EnvState) {
	c.Set("env", s)
	c.Say("%d shared", s.Shared)
	for _, group := range []struct {
		what string
		keys []string
	}{{"missing", s.Missing}, {"local edits", s.Differs}, {"waiting for programs to stop", s.Waiting}} {
		if len(group.keys) > 0 {
			c.Say("%s  %s", group.what, strings.Join(group.keys, ", "))
			c.Attention()
		}
	}
}

func prepareEnv(c *cli.Ctx, p Project, root string) error {
	v, _, offline, e := fetchBook(c, c.Node, p.Name)
	if e != nil {
		return e
	}
	if offline {
		c.Note("The hub is away. Using the last encrypted copy.")
		c.Attention()
	}
	missing, e := seedLocal(c, c.Node, p, root, v)
	if e != nil {
		return e
	}
	s, e := deliver(c, c.Node, p, root, v, "", nil, false, false)
	s.Missing = append(s.Missing, missing...)
	reportEnv(c, s)
	kept := map[string]int{}
	for _, item := range v.Items {
		if name := elsewhere(c.Node, item); name != "" {
			kept[name]++
		}
	}
	for _, name := range slices.Sorted(maps.Keys(kept)) {
		c.Say("%d kept on %s only. See lynk env list", kept[name], name)
	}
	return e
}

func input(c *cli.Ctx) (string, error) {
	var b []byte
	var e error
	if f, ok := c.In.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		c.Note("New value (hidden)")
		b, e = term.ReadPassword(int(f.Fd()))
	} else {
		b, e = io.ReadAll(io.LimitReader(c.In, 1<<20))
	}
	if e != nil || len(b) >= 1<<20 || bytes.IndexByte(b, 0) >= 0 {
		return "", errors.New("cannot read a value from stdin")
	}
	s := strings.TrimRight(string(b), "\r\n")
	if strings.Contains(s, "'") && strings.ContainsAny(s, "$\"\\") {
		return "", errors.New("this combination of quotes and special characters is not portable. Use a secret file")
	}
	return quote(s), nil
}

func envCommand(verb string) func(*cli.Ctx) error {
	return func(c *cli.Ctx) error {
		n := c.Node
		p, root, e := here(c, n, c.Dir)
		if e != nil {
			return e
		}
		if verb != "list" && p.liveMain(c, n, root) {
			return errLive
		}
		v, rev, offline, e := fetchBook(c, n, p.Name)
		if e != nil {
			return e
		}
		if offline {
			c.Note("The hub is away. Using the last encrypted copy.")
		}
		file := c.Text("--file")
		if file != "" && (!relative(file) || !envName(file)) {
			return errPrivate
		}
		if verb == "list" || verb == "pull" {
			s, e := deliver(c, n, p, root, v, file, nil, verb == "pull", verb == "list")
			if e != nil {
				return e
			}
			if verb == "list" {
				var conflicts []string
				for _, id := range slices.Sorted(maps.Keys(v.Conflicts)) {
					f, k, _ := strings.Cut(id, "\x00")
					if file != "" && file != f {
						continue
					}
					arg := k + " --file " + f
					if k == "" {
						arg = f
					}
					for i, a := range v.Conflicts[id] {
						action := "value"
						if a.Removed {
							action = "removal"
						} else if a.Value.Mode != "" {
							action = "local setting"
						}
						line := fmt.Sprintf("%s conflict. Run lynk env resolve %s --copy 0 for the hub or --copy %d for the %s from %s", label(id), arg, i+1, action, a.Machine)
						c.Say("%s", line)
						conflicts = append(conflicts, line)
					}
				}
				if len(conflicts) > 0 {
					c.Attention()
					c.Set("conflicts", conflicts)
				}
				stale := stalePrograms(c, root, v)
				for _, id := range slices.Sorted(maps.Keys(v.Items)) {
					f, k, _ := strings.Cut(id, "\x00")
					if file != "" && file != f {
						continue
					}
					item := v.Items[id]
					status := item.Mode
					if status == "" {
						status = "shared"
						if k != "" {
							if got, ok := os.LookupEnv(k); ok && got != value(string(item.Raw)) {
								status += " (stale shell value)"
							}
							if stale[k] {
								status += " (stale running program)"
							}
						}
					}
					c.Say("%s  %s", label(id), status)
				}
				for _, f := range envFiles(c, p, root, v) {
					if file != "" && file != f {
						continue
					}
					text, _, e := readPrivate(c, root, f)
					if e != nil {
						continue
					}
					m, _ := values(text)
					for _, k := range slices.Sorted(maps.Keys(m)) {
						if _, ok := v.Items[f+"\x00"+k]; !ok {
							c.Say("%s:%s  unshared", f, k)
						}
					}
				}
			}
			reportEnv(c, s)
			return nil
		}
		if offline && verb != "take" {
			return node.ErrAway
		}
		_, seen, e := marks(n, root)
		if e != nil {
			return e
		}
		take := map[string]bool{}
		for _, key := range c.All("key") {
			id, e := choose(c, p, root, v, file, key)
			if e != nil {
				return e
			}
			f, k, _ := strings.Cut(id, "\x00")
			old, known := v.Items[id]
			shared := known && old.Mode == ""
			if len(v.Conflicts[id]) > 0 && verb != "resolve" && verb != "take" {
				return cli.Fix("env_conflict", "choose a recovered copy first", "lynk env list", false)
			}
			switch verb {
			case "resolve":
				choices := v.Conflicts[id]
				index := c.Int("--copy")
				if len(choices) == 0 || !c.Has("--copy") || index < 0 || index > len(choices) {
					return cli.Fix("env_conflict", "choose a copy number", "lynk env list", false)
				}
				if index > 0 {
					a := choices[index-1]
					if a.Removed {
						delete(v.Items, id)
					} else {
						v.Items[id] = a.Value
					}
				}
				delete(v.Conflicts, id)
				if item, ok := v.Items[id]; ok && item.Mode == "" {
					take[id] = true
				}
			case "take":
				if !shared {
					return errors.New("the key or file is not shared")
				}
				take[id] = true
			case "rm":
				delete(v.Items, id)
			case "local", "keep":
				if shared {
					return cli.Fix("env_shared", "stop sharing it first", "lynk env rm KEY --file FILE", true)
				}
				mode := "local"
				if verb == "keep" {
					mode = "kept on " + n.Name
				}
				v.Items[id] = entry{Mode: mode}
			case "share", "set":
				if known && old.Mode != "" {
					return cli.Fix("env_local", "remove its local or kept status first", "lynk env rm KEY --file FILE", true)
				}
				text, exists, e := readPrivate(c, root, f)
				if e != nil {
					return e
				}
				raw := text
				if verb == "set" {
					if k == "" {
						return errors.New("give a key name")
					}
					raw, e = input(c)
					if e != nil {
						return e
					}
				} else if k != "" {
					m, e := values(text)
					if e != nil {
						return e
					}
					raw, exists = m[k]
				}
				if verb == "share" && !exists {
					return errors.New("the key or file is missing here")
				}
				if len(raw) == 0 || k != "" && placeholder.MatchString(strings.TrimSpace(value(raw))) {
					return errors.New("empty or placeholder value left unshared")
				}
				if shared && (verb != "set" || seen[id] != "") && !c.Has("--replace") && mark(n, string(old.Raw), k) != seen[id] && mark(n, string(old.Raw), k) != mark(n, raw, k) {
					return errConflict
				}
				v.Items[id] = entry{Raw: []byte(raw)}
				take[id] = true
			}
		}
		if verb != "take" {
			if e = publishBook(c, n, v, rev); e != nil {
				return e
			}
		}
		if len(take) > 0 {
			if verb == "share" {
				take = nil
			}
			s, e := deliver(c, n, p, root, v, file, take, verb != "share", false)
			if e != nil {
				return e
			}
			reportEnv(c, s)
		}
		c.Say("%d updated", len(c.All("key")))
		return nil
	}
}

// Fill gaps in a worktree from its own main checkout, never from a live one.
func seedLocal(ctx context.Context, n *node.Node, p Project, root string, v book) ([]string, error) {
	if p.mainCheckout(ctx, n, root) {
		return nil, nil
	}
	done, e := lock(ctx, n, "env:"+root)
	if e != nil {
		return nil, e
	}
	defer done()
	common, e := git(ctx, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if e != nil {
		return nil, e
	}
	main := filepath.Dir(common)
	files := map[string]bool{}
	if !p.Live {
		for _, file := range envFiles(ctx, p, main, v) {
			files[file] = true
		}
	}
	for id, item := range v.Items {
		if item.Mode != "" {
			file, _, _ := strings.Cut(id, "\x00")
			files[file] = true
		}
	}
	var absent []string
	for _, file := range slices.Sorted(maps.Keys(files)) {
		text, exists, e := readPrivate(ctx, root, file)
		if e != nil {
			if !private(ctx, main, file) {
				continue
			}
			return nil, e
		}
		source := ""
		if !p.Live && private(ctx, main, file) {
			source, _, e = readPrivate(ctx, main, file)
			if e != nil {
				return nil, e
			}
		}
		if !envName(file) {
			if !exists && source != "" {
				if e = writePrivate(ctx, root, file, "", source); e != nil {
					return nil, e
				}
			} else if !exists {
				absent = append(absent, file)
			}
			continue
		}
		current, e := values(text)
		if e != nil {
			return nil, e
		}
		src, e := values(source)
		if e != nil {
			return nil, e
		}
		changes := map[string]string{}
		for k, raw := range src {
			id := file + "\x00" + k
			item, known := v.Items[id]
			if _, has := current[k]; has || known && item.Mode == "" || dbKey(p, file, k) || !validItem(file, k) {
				continue
			}
			changes[k] = raw
			current[k] = raw
		}
		for id, item := range v.Items {
			f, k, _ := strings.Cut(id, "\x00")
			if _, ok := current[k]; f == file && item.Mode != "" && !ok && elsewhere(n, item) == "" {
				absent = append(absent, label(id))
			}
		}
		if len(changes) > 0 {
			next, e := update(text, changes)
			if e != nil {
				return nil, e
			}
			if e = writePrivate(ctx, root, file, text, next); e != nil {
				return nil, e
			}
		}
	}
	return absent, nil
}

// elsewhere is the other machine a key was kept on by choice. That it is not here is no trouble.
func elsewhere(n *node.Node, item entry) string {
	name, kept := strings.CutPrefix(item.Mode, "kept on ")
	if !kept || name == n.Name {
		return ""
	}
	return name
}

// SavedEnv only accepts a file whose exact values can be recreated from the current vault.
func SavedEnv(ctx context.Context, n *node.Node, root, file string) bool {
	if !envName(file) {
		return false
	}
	p, ok := Of(ctx, n, root)
	if !ok {
		return false
	}
	text, exists, e := readPrivate(ctx, root, file)
	if e != nil || !exists {
		return false
	}
	v, _, offline, e := fetchBook(ctx, n, p.Name)
	if e != nil || offline {
		return false
	}
	return matchesBook(v, file, text)
}
func matchesBook(v book, file, text string) bool {
	fields, e := parse(text)
	if e != nil || len(fields) == 0 {
		return false
	}
	for _, f := range fields {
		item, ok := v.Items[file+"\x00"+f.key]
		if !ok || item.Mode != "" || string(item.Raw) != text[f.start:f.end] {
			return false
		}
	}
	return true
}
