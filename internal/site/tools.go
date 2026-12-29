package site

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

var toolName = regexp.MustCompile(`^[a-zA-Z0-9_]+$`)

func printable(v any) bool {
	switch v := v.(type) {
	case string:
		for _, r := range v {
			if !unicode.IsPrint(r) {
				return false
			}
		}
	case []any:
		for _, x := range v {
			if !printable(x) {
				return false
			}
		}
	case map[string]any:
		for k, x := range v {
			if !printable(k) || !printable(x) {
				return false
			}
		}
	}
	return true
}

func (t Tool) schema() (*jsonschema.Schema, error) {
	bad := fmt.Errorf("give %s a printable JSON Schema with type object, at most 8 KB and no external references", t.Name)
	if len(t.Input) > 8<<10 {
		return nil, bad
	}
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(t.Input))
	obj, _ := doc.(map[string]any)
	if err != nil || obj["type"] != "object" || !printable(obj) {
		return nil, bad
	}
	c := jsonschema.NewCompiler()
	c.UseLoader(jsonschema.SchemeURLLoader{})
	const id = "https://site.invalid/input"
	if c.AddResource(id, doc) != nil {
		return nil, bad
	}
	schema, err := c.Compile(id)
	if err != nil {
		return nil, bad
	}
	return schema, nil
}

func checkTools(site string, tools []Tool) error {
	if len(tools) > 30 {
		return errors.New("keep at most 30 tools per site")
	}
	seen := map[string]bool{}
	for _, t := range tools {
		if !toolName.MatchString(t.Name) || len(site)+1+len(t.Name) > 64 || seen[t.Name] {
			return errors.New("use distinct tool names with letters, digits and underscores. Keep SITE_TOOL within 64 characters")
		}
		seen[t.Name] = true
		if strings.TrimSpace(t.About) == "" || utf8.RuneCountInString(t.About) > 500 || !printable(t.About) {
			return fmt.Errorf("describe %s in 1 to 500 printable characters", t.Name)
		}
		if _, err := t.schema(); err != nil {
			return err
		}
	}
	return nil
}

func findTool(tools []Tool, name string) Tool {
	for _, t := range tools {
		if t.Name == name {
			return t
		}
	}
	return Tool{}
}

// RoundTrip goes straight to the loopback port, without proxies or redirects.
var lookupTransport = &http.Transport{DisableKeepAlives: true}

func appRequest(ctx context.Context, target, key, name string, data []byte) ([]byte, error) {
	method, path, limit := "GET", "/.lynk/tools", 512<<10
	if name != "" {
		method, path, limit = "POST", path+"/"+name, 100<<10
	}
	req, err := http.NewRequestWithContext(ctx, method, target+path, bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("check the app port")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if name != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := lookupTransport.RoundTrip(req)
	if err != nil {
		return nil, errors.New("the app did not answer. Check site logs")
	}
	defer res.Body.Close()
	if name == "" && res.StatusCode == http.StatusNotFound {
		return []byte("[]"), nil
	}
	if res.StatusCode/100 != 2 {
		return nil, fmt.Errorf("the app returned HTTP %d. Check %s and LYNK_KEY", res.StatusCode, path)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, int64(limit+1)))
	if err != nil {
		return nil, errors.New("could not read the answer. Check site logs")
	}
	if key != "" && bytes.Contains(b, []byte(key)) {
		return nil, errors.New("the app returned its own key. Remove it from the answer")
	}
	if len(b) > limit {
		if name == "" {
			return nil, errors.New("keep the tool list under 512 KB")
		}
		b = append(b[:limit], "\n[Answer cut at 100 KB. Narrow the lookup.]"...)
	}
	return b, nil
}

func declarations(b []byte, site, key string) ([]Tool, error) {
	var list []struct {
		Name, About string
		Input       json.RawMessage
	}
	if !utf8.Valid(b) || json.Unmarshal(b, &list) != nil || list == nil {
		return nil, errors.New("return a JSON list of tools with name, about and input")
	}
	tools := make([]Tool, 0, len(list))
	for _, item := range list {
		// Object key order and JSON whitespace do not change the declaration.
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(item.Input))
		if err != nil || len(item.Input) > 8<<10 {
			return nil, errors.New("give each tool an input schema of at most 8 KB")
		}
		input, _ := json.Marshal(doc)
		if key != "" && (strings.Contains(item.Name, key) || strings.Contains(item.About, key) || bytes.Contains(input, []byte(key))) {
			return nil, errors.New("remove LYNK_KEY from the tool list")
		}
		tools = append(tools, Tool{item.Name, item.About, string(input)})
	}
	return tools, checkTools(site, tools)
}

// Lookups may overlap a backup or deployment. Count them separately so even
// a stalled app cannot hold up a stop or a switch.
func (m *manager) lookup(ctx context.Context, q request, r io.Reader) (ans response, err error) {
	m.mu.Lock()
	if m.lookups == nil {
		m.lookups = make(map[string]int)
	}
	if m.lookups[q.Name] >= 8 {
		m.mu.Unlock()
		return ans, errors.New("eight lookups are already running for this site. Try again shortly")
	}
	m.lookups[q.Name]++
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.lookups[q.Name]--
		if m.lookups[q.Name] == 0 {
			delete(m.lookups, q.Name)
		}
		m.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	f, err := m.Newest(ctx)
	if err != nil {
		return ans, err
	}
	if q.Base != f.Data["sites/"+q.Name+".yaml"] {
		return ans, errors.New("this site changed. Check site show and try again")
	}
	s, err := Get(f, q.Name)
	if err != nil || s.On != m.Name || !active(s) || !sitePort(s.Port) || s.Kind == "static" {
		return ans, fmt.Errorf("site is not live. Check lynk site show %s", q.Name)
	}
	key := Key(m.Node, s)
	var saved Tool
	var data []byte
	if q.Action == "call" {
		saved = findTool(s.Tools, q.Service)
		if saved.Name == "" || key == "" {
			return ans, fmt.Errorf("tool not allowed. Review lynk site tools %s", s.Name)
		}
		start := time.Now()
		defer func() {
			outcome := "ok"
			if err != nil {
				outcome = "failed"
			}
			m.Log.Info("lookup", "tool", s.Name+"_"+saved.Name, "duration", time.Since(start).Round(time.Millisecond), "outcome", outcome)
		}()
		schema, e := saved.schema()
		if e != nil {
			return ans, e
		}
		input, e := jsonschema.UnmarshalJSON(io.LimitReader(r, (1<<20)+1))
		obj, ok := input.(map[string]any)
		if e != nil || !ok || schema.Validate(obj) != nil {
			return ans, fmt.Errorf("send a JSON object matching the input in lynk site tools %s", s.Name)
		}
		data, _ = json.Marshal(obj)
	}
	live := func() (deployment, bool) {
		var d deployment
		ok := read(m.Data("sites", s.Name, "live.json"), &d) == nil && d.Version == s.Version &&
			active(s) && mounted(s) == nil && s.matches(d) && !exists(m.Data("sites", s.Name, "check-data")) &&
			!exists(m.Data("sites", s.Name, journal))
		return d, ok
	}
	slot, ok := live()
	if !ok {
		return ans, fmt.Errorf("site is not live. Check lynk site show %s", s.Name)
	}
	sameSlot := func() bool {
		current, ok := live()
		return ok && current.Slot == slot.Slot
	}
	updated := errors.New("the site was just updated. Try again")
	requestApp := func(name string, body []byte) ([]byte, error) {
		valid := s.Kind == "proxy" && slot.Target == "http://"+s.To && validate(f, s) == nil
		if containerized(s) {
			valid = owns(ctx, m.Node, slot.ID, slot.Target)
		}
		if !sameSlot() {
			return nil, updated
		}
		if !valid {
			return nil, fmt.Errorf("cannot confirm the app port. Check lynk site show %s", s.Name)
		}
		b, err := appRequest(ctx, slot.Target, key, name, body)
		if !sameSlot() {
			return nil, updated
		}
		return b, err
	}
	b, err := requestApp("", nil)
	if err != nil {
		return ans, err
	}
	tools, err := declarations(b, s.Name, key)
	if err != nil {
		return ans, err
	}
	if q.Action == "tools" {
		return response{Tools: tools}, nil
	}
	if findTool(tools, saved.Name) != saved {
		return ans, fmt.Errorf("%s changed or is missing. Review lynk site tools %s and allow it again to accept the change", saved.Name, s.Name)
	}
	b, err = requestApp(saved.Name, data)
	return response{Text: string(b)}, err
}

// Call runs a lookup against the exact settings the caller saw. The host
// refuses stale settings, including a revocation that has not reached us yet.
func Call(ctx context.Context, n *node.Node, f settings.Files, s Site, name string, data io.Reader) (string, error) {
	if !active(s) || s.Kind == "static" {
		return "", fmt.Errorf("no live app. Check lynk site show %s", s.Name)
	}
	if !toolName.MatchString(name) || findTool(s.Tools, name).Name == "" {
		return "", fmt.Errorf("tool not allowed. Review lynk site tools %s", s.Name)
	}
	b, err := io.ReadAll(io.LimitReader(data, (1<<20)+1))
	if err != nil || len(b) > 1<<20 || !utf8.Valid(b) {
		return "", errors.New("send up to 1 MB of UTF-8 JSON")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	q := request{Action: "call", Name: s.Name, Service: name, Base: f.Data["sites/"+s.Name+".yaml"]}
	ans, err := send(ctx, n, s.On, q, bytes.NewReader(b))
	return ans.Text, err
}

func callCommand(c *cli.Ctx) error {
	if err := settings.GoodName(c.Text("name")); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(c, 20*time.Second)
	defer cancel()
	f, err := c.Node.Newest(ctx)
	if err != nil {
		return err
	}
	s, err := Get(f, c.Text("name"))
	if err != nil {
		return err
	}
	var data io.Reader = strings.NewReader("{}")
	if file := c.Text("--data"); file == "-" {
		data = c.In
	} else if file != "" {
		in, err := os.Open(file)
		if err != nil {
			return err
		}
		defer in.Close()
		data = in
	}
	answer, err := Call(ctx, c.Node, f, s, c.Text("tool"), data)
	if err == nil {
		c.Set("answer", answer)
		c.Say("%s", answer)
	}
	return err
}

func (t Tool) hash() string {
	b, _ := json.Marshal(t)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func toolsCommand(c *cli.Ctx, f settings.Files, s Site) error {
	allow, deny := c.All("--allow"), c.All("--deny")
	q := request{Name: s.Name, Action: "tools", By: c.By, Base: f.Data["sites/"+s.Name+".yaml"]}
	var offered []Tool
	if active(s) && s.Kind != "static" && (len(deny) == 0 || len(allow) > 0) {
		ctx, cancel := context.WithTimeout(c, 20*time.Second)
		defer cancel()
		ans, err := send(ctx, c.Node, s.On, q, nil)
		if err != nil {
			return err
		}
		offered = ans.Tools
	}
	if c.Has("--expect") && len(allow) != 1 {
		return errors.New("use --expect with one --allow")
	}
	for _, name := range deny {
		if name == "" || findTool(s.Tools, name).Name == "" || slices.Contains(allow, name) {
			return errors.New("deny a saved tool without allowing it at the same time")
		}
		s.Tools = slices.DeleteFunc(s.Tools, func(t Tool) bool { return t.Name == name })
	}
	for _, name := range allow {
		t := findTool(offered, name)
		if t.Name == "" {
			return fmt.Errorf("choose a tool offered by the live app. Check lynk site tools %s", s.Name)
		}
		if c.Has("--expect") && c.Text("--expect") != t.hash() {
			return errors.New("the tool changed. Review it again before allowing")
		}
		s.Tools = slices.DeleteFunc(s.Tools, func(old Tool) bool { return old.Name == name })
		s.Tools = append(s.Tools, t)
	}
	if len(deny) == 0 || len(allow) > 0 {
		showTools(c, s, offered)
	}
	if len(allow) == 0 && len(deny) == 0 {
		if s.Salt == "" && len(offered) > 0 {
			c.Say("After you allow a tool, requests carry LYNK_KEY.")
		}
		return nil
	}
	q.Action = "tools-save"
	if s.Salt == "" && len(allow) > 0 {
		s = WithSalt(s)
		q.Action = "set" // the app needs its key before the first call
	}
	q.Spec = settings.Encode(s)
	if _, err := follow(c, s.On, q, nil); err != nil {
		return err
	}
	for _, name := range deny {
		c.Say("Removed %s", name)
	}
	return nil
}

func showTools(c *cli.Ctx, s Site, offered []Tool) {
	rows := []object{}
	for _, t := range offered {
		saved := findTool(s.Tools, t.Name)
		state := "offered"
		row := object{"tool": t, "hash": t.hash()}
		if saved == t {
			state = "allowed"
		} else if saved.Name != "" {
			state = "changed"
			row["saved"] = saved
			c.Say("%s was allowed with %s\n%s", saved.Name, saved.About, saved.Input)
		}
		row["state"] = state
		rows = append(rows, row)
		c.Say("%s (%s)  %s\n%s", t.Name, state, t.About, t.Input)
	}
	for _, t := range s.Tools {
		if findTool(offered, t.Name).Name == "" {
			rows = append(rows, object{"tool": t, "state": "unavailable"})
			c.Say("%s (saved but unavailable)  %s\n%s", t.Name, t.About, t.Input)
		}
	}
	c.Set("tools", rows)
	if len(rows) == 0 {
		c.Say("No lookups offered.")
	}
}

// Lookups is the list agents can see without contacting the app.
func (s Site) Lookups() []Tool {
	if !active(s) || s.Kind == "static" || s.Salt == "" || settings.GoodName(s.Name) != nil || checkTools(s.Name, s.Tools) != nil {
		return nil
	}
	return s.Tools
}
