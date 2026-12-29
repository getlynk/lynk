package site

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/getlynk/lynk/internal/cli"
	"golang.org/x/term"
)

type KeyNeed struct {
	Name string `json:"name"`
	Need string `json:"need"`
	Set  bool   `json:"set"`
	Why  string `json:"why"`
}

var expression = regexp.MustCompile(`\$\$|\$([a-zA-Z_][a-zA-Z_0-9]*)|\$\{([a-zA-Z_][a-zA-Z_0-9]*)(:?[?+-])?([^}]*)\}`)

// Read Compose's unexpanded values. Neither the values nor defaults belong in a plan.
func composeKeys(doc model) []KeyNeed {
	needs := map[string]KeyNeed{}
	add := func(name, need, why string) {
		if !envKey.MatchString(name) || name == "LYNK_URL" || name == "LYNK_KEY" {
			return
		}
		old := needs[name]
		if old.Need == "required" && (old.Why != "" || why == "") || old.Need == "wanted" && need == "optional" {
			return
		}
		needs[name] = KeyNeed{Name: name, Need: need, Why: why}
	}
	var walk func(any)
	walk = func(v any) {
		switch a := v.(type) {
		case object:
			for _, x := range a {
				walk(x)
			}
		case []any:
			for _, x := range a {
				walk(x)
			}
		case string:
			for _, m := range expression.FindAllStringSubmatch(a, -1) {
				if m[0] == "$$" {
					continue
				}
				name := m[1] + m[2]
				switch m[3] {
				case "?", ":?":
					why := strings.TrimSpace(m[4])
					if strings.Contains(why, "$") {
						why = ""
					}
					add(name, "required", why)
				case "":
					add(name, "wanted", "")
				default:
					add(name, "optional", "")
				}
			}
		}
	}
	for _, group := range []map[string]object{doc.Services, doc.Networks, doc.Volumes, doc.Configs, doc.Secrets} {
		for _, item := range group {
			walk(item)
		}
	}
	for _, svc := range doc.Services {
		switch env := svc["environment"].(type) {
		case []any:
			for _, v := range env {
				if k, ok := v.(string); ok {
					add(k, "wanted", "")
				}
			}
		case object:
			for k, v := range env {
				if v == nil {
					add(k, "wanted", "")
				}
			}
		}
	}
	keys := []KeyNeed{}
	for _, name := range slices.Sorted(maps.Keys(needs)) {
		keys = append(keys, needs[name])
	}
	return keys
}

func keyStatus(keys []KeyNeed, saved []string) []KeyNeed {
	keys = slices.Clone(keys)
	for i := range keys {
		keys[i].Set = slices.Contains(saved, keys[i].Name)
	}
	return keys
}
func (k KeyNeed) label() string {
	if k.Why != "" {
		return k.Name + " (" + k.Why + ")"
	}
	return k.Name
}
func missingKeys(s Site, keys []KeyNeed, need string) *cli.Problem {
	var missing []string
	for _, k := range keys {
		if !k.Set && k.Need == need {
			missing = append(missing, k.label())
		}
	}
	if len(missing) == 0 {
		return nil
	}
	cmd := "lynk site env " + s.Name + " --ask --on " + s.On
	return &cli.Problem{Code: "keys_missing", Text: "Missing " + need + " keys: " + strings.Join(missing, ", ") + ". Run " + cmd, Next: []cli.Next{{Command: cmd, Why: "Enter missing keys without showing their values"}}}
}
func showKeys(c *cli.Ctx, keys []KeyNeed) {
	if keys == nil {
		keys = []KeyNeed{}
	}
	c.Set("keys", keys)
	for _, k := range keys {
		status := "missing"
		if k.Set {
			status = "set"
		}
		c.Say("Key  %s  %s  %s", k.label(), k.Need, status)
	}
}

func askKeys(c *cli.Ctx, on string, q request) (io.Reader, error) {
	f, ok := c.In.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		return nil, errors.New("--ask needs a terminal. Pipe NAME=value lines to lynk site env " + q.Name + " - instead")
	}
	ans, err := send(c, c.Node, on, q, nil)
	if err != nil {
		return nil, err
	}
	var patch strings.Builder
	for _, k := range ans.State.Keys {
		if k.Set {
			continue
		}
		c.Note("%s, %s (hidden, Enter skips)", k.label(), k.Need)
		value, e := term.ReadPassword(int(f.Fd()))
		c.Note("")
		if e != nil {
			return nil, e
		}
		if len(value) == 0 {
			continue
		}
		if strings.ContainsAny(string(value), "\r\n") {
			return nil, errors.New("enter one line per key")
		}
		// Compose has no way to write these between quotes, and one broken line breaks the whole file.
		if v := string(value); strings.HasSuffix(v, `\`) || strings.Contains(v, `\'`) {
			return nil, errors.New(k.Name + " has a backslash at the end or before a quote. Compose cannot read that. Choose another value")
		}
		fmt.Fprintf(&patch, "%s='%s'\n", k.Name, strings.ReplaceAll(string(value), "'", "\\'"))
	}
	if patch.Len() == 0 {
		return nil, nil
	}
	return strings.NewReader(patch.String()), nil
}
