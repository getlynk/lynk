package artifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/getlynk/lynk/internal/artifact/convert"
	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/artifact/web"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"golang.org/x/text/unicode/norm"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type fields = map[string]any

func Commands() []cli.Command {
	var all []cli.Command
	add := func(verb, help string, args ...cli.Arg) {
		all = append(all, cli.Command{Noun: "artifact", Verb: verb, Summary: help, Args: args, Run: func(c *cli.Ctx) error { return command(c, verb) }})
	}
	w, o, y, n := cli.Word, cli.Option, cli.Yes, cli.Count
	link := w("link", "LINK", "a link or ID, optionally ending in /v/N")
	days := n("--days", "how long it stays")
	hidden := y("--hidden", "include hidden files")
	note := o("--note", "TEXT", "what changed")
	offset, limit := n("--offset", "skip this many characters"), n("--limit", "at most this many characters")
	out := o("--output", "PATH", "where to save it, or - for stdout")
	out.Short = "-o"
	add("publish", "publish a file or folder for 7 days by default", w("path", "PATH", "- reads a pipe with --as"), o("--title", "TEXT", "default to the heading or file name"), o("--to", "LINK", "add a version, with /v/N to check the last version"), note, o("--recipe", "TEXT", "how to make it again, or @FILE"), o("--from", "SOURCE", "a file, link or web address").Several(), days, y("--keep", "never expire"), o("--answers", "ASK", "the request it answers"), o("--as", "NAME", "file name"), o("--entry", "FILE", "open this file first"), hidden, y("--allow-secrets", "the match is a false alarm"))
	add("list", "search titles and contents", w("words", "WORDS", "").Maybe().Several(), y("--trash", "search the trash"), n("--limit", "most to list").Or("50"))
	add("show", "show versions, files, sources and requests", link)
	add("read", "read the contents and recipe", link, w("file", "FILE", "only this file").Maybe(), offset, limit)
	add("diff", "compare with the previous version", link, n("--since", "compare with this version"), offset, limit)
	add("get", "download and check the files", link, out, hidden, y("--force", "replace existing files"))
	add("rollback", "publish an old version again", link, cli.Arg{Name: "version", Meta: "VERSION", Is: cli.Number}, note)
	add("rename", "change the title", link, w("title", "TITLE", ""))
	add("keep", "keep forever or set a lifetime", link, days)
	add("asks", "list requests", link.Maybe(), y("--all", "include finished requests"))
	add("answer", "close a request with a message", w("ask", "ASK", ""), w("text", "TEXT", ""), y("--done", "mark it done instead of declining"))
	add("rm", "move to the trash for up to 30 days", link)
	add("restore", "bring back from the trash", link)
	return append(all, backupCommand, recoverCommand, convert.Command, cli.Command{Noun: "admin", Verb: "mcp", Summary: "serve artifact and site tools over standard input and output", Run: mcp})
}

type client struct {
	context.Context
	*node.Node
}

func (x client) call(method, path string, in, out any) error {
	err := x.JSON(x.Context, x.Settings().Network().Hub, method, "/artifact/api/"+path, in, out)
	var f *node.Failed
	var msg struct {
		Error   string
		Latest  int
		Missing store.Missing
	}
	if errors.As(err, &f) && json.Unmarshal([]byte(f.Text), &msg) == nil && msg.Error != "" {
		if msg.Latest > 0 {
			return store.Conflict{Latest: msg.Latest}
		}
		if len(msg.Missing) > 0 {
			return msg.Missing
		}
		return errors.New(msg.Error)
	}
	return err
}

var linkRE = regexp.MustCompile(`^(?:https?://[^/]+/a/)?([0-9a-hjkmnp-tv-z]{16})(?:/v/([1-9][0-9]*))?/?(?:[?#].*)?$`)

func parse(link string) (string, int, error) {
	m := linkRE.FindStringSubmatch(strings.TrimSpace(link))
	if m == nil {
		return "", 0, errors.New("use an artifact link or ID")
	}
	n, err := strconv.Atoi(m[2])
	if m[2] != "" && err != nil {
		return "", 0, errors.New("invalid version")
	}
	return m[1], n, nil
}
func (x client) item(id string, n int) (store.Item, store.Version, error) {
	var item store.Item
	if err := x.call("GET", fmt.Sprintf("artifacts/%s?version=%d", id, n), nil, &item); err != nil {
		return item, store.Version{}, err
	}
	v, err := item.Get(n)
	return item, v, err
}
func result(c *cli.Ctx, v any) {
	b, _ := json.Marshal(v)
	var m fields
	json.Unmarshal(b, &m)
	for k, v := range m {
		c.Set(k, v)
	}
}
func command(c *cli.Ctx, verb string) error {
	x := client{c, c.Node}
	var id string
	var n int
	var err error
	if c.Has("link") {
		id, n, err = parse(c.Text("link"))
		if err != nil {
			return err
		}
		c.Set("id", id)
	}
	p := "artifacts/" + id
	expires := ""
	if c.Has("--days") {
		expires = c.Text("--days") + "d"
	}
	change := func(method, route, text string, in any) error {
		if err := x.call(method, route, in, nil); err != nil {
			return err
		}
		c.Say("%s", text)
		return nil
	}
	switch verb {
	case "publish":
		return publish(c, x, expires)
	case "rollback":
		var item store.Item
		if err := x.call("POST", p+"/versions", store.Draft{Back: c.Int("version"), Note: c.Text("--note"), Request: store.NewID()}, &item); err != nil {
			return err
		}
		result(c, item)
		v, _ := item.Get(0)
		c.Set("version_link", v.Link)
		c.Say("%s\nversion %d", item.Link, item.Latest)
		return nil
	case "rm":
		return change("DELETE", p, "in the trash for up to 30 days unless space is needed", nil)
	case "restore":
		return change("POST", p+"/restore", "restored", nil)
	case "rename":
		return change("PATCH", p, "renamed", fields{"title": c.Text("title")})
	case "keep":
		return change("POST", p+"/expiry", "done", fields{"expires": expires, "keep": expires == ""})
	case "answer":
		ask := store.IDOrNone(c.Text("ask"))
		if ask == "" {
			return errors.New("use the request ID")
		}
		state := "declined"
		if c.Has("--done") {
			state = "done"
		}
		c.Set("id", ask)
		return change("PATCH", "asks/"+ask, "answered", fields{"state": state, "answer": c.Text("text")})
	case "list":
		var out struct {
			Artifacts []store.Item `json:"artifacts"`
			Total     int          `json:"total"`
			Some      bool         `json:"only_some_words"`
		}
		q := url.Values{"find": {strings.Join(c.All("words"), " ")}, "limit": {c.Text("--limit")}}
		if c.Has("--trash") {
			q.Set("trashed", "1")
		}
		if err := x.call("GET", "artifacts?"+q.Encode(), nil, &out); err != nil {
			return err
		}
		result(c, out)
		for _, i := range out.Artifacts {
			c.Say("%s  v%d  %s", i.Link, i.Latest, i.Title)
		}
		c.Say("%d of %d", len(out.Artifacts), out.Total)
		return nil
	}
	var item store.Item
	var v store.Version
	if verb != "asks" {
		item, v, err = x.item(id, n)
		if err != nil {
			return err
		}
	}
	switch verb {
	case "get":
		return download(c, x, id, v)
	case "read", "diff":
		var text string
		if verb == "diff" {
			text, err = difference(c, x, item, v)
		} else {
			text, err = read(c, x, id, v)
		}
		if err != nil {
			return err
		}
		chars := []rune(text)
		off, limit := c.Int("--offset"), c.Int("--limit")
		if off < 0 || limit < 0 {
			return errors.New("offset and limit must be zero or more")
		}
		chars = chars[min(off, len(chars)):]
		text = string(chars)
		if limit > 0 && len(chars) > limit {
			text = fmt.Sprintf("%s\n[%d more characters, continue with --offset %d]", string(chars[:limit]), len(chars)-limit, off+limit)
		}
		c.Set("content", text)
		c.Say("%s", text)
		return nil
	case "show":
		result(c, item)
		c.Set("version_link", v.Link)
		c.Set("shown_version", v.Number)
		c.Say("%s  %s", item.Title, item.Link)
		for _, a := range item.Versions {
			c.Say("v%d  %s  %s  %s", a.Number, a.Created, a.By, a.Note)
		}
		for _, f := range v.Files {
			c.Say("%s  %d bytes", f.Path, f.Size)
		}
		for _, src := range v.Sources {
			c.Say("from %s  changed=%t", src.Name, src.Changed)
		}
		if v.Recipe != "" {
			c.Say("Recipe\n%s", v.Recipe)
		}
	}
	var out struct{ Asks []store.Ask }
	route := "asks?item=" + id
	if verb == "asks" && !c.Has("--all") {
		route += "&state=waiting"
	}
	if err := x.call("GET", route, nil, &out); err != nil {
		return err
	}
	c.Set("asks", out.Asks)
	for _, a := range out.Asks {
		c.Say("%s  %s  %s v%d  %s\n%s  %s\n%s", a.ID, a.State, a.Title, a.Version, a.Link, a.By, a.Text, a.Answer)
	}
	if len(out.Asks) == 0 && verb == "asks" {
		c.Say("nothing is waiting")
	}
	return nil
}

func (x client) fetch(path string, w io.Writer) error {
	r, err := x.Peer(x.Context, x.Settings().Network().Hub, "GET", "/artifact/"+path, nil, nil)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	_, err = io.Copy(w, r.Body)
	return err
}
func filePath(id string, n int, kind, name string) string {
	return fmt.Sprintf("api/artifacts/%s/versions/%d/%s/%s", id, n, kind, (&url.URL{Path: name}).EscapedPath())
}
func (x client) words(id string, n int, f store.File) (string, error) {
	var b bytes.Buffer
	if f.Size < 20<<20 {
		if err := x.fetch(filePath(id, n, "files", f.Path), &b); err != nil {
			return "", err
		}
		if !bytes.Contains(b.Bytes(), []byte{0}) {
			return b.String(), nil
		}
		b.Reset()
	}
	err := x.fetch(filePath(id, n, "text", f.Path), &b)
	return b.String(), err
}
func read(c *cli.Ctx, x client, id string, v store.Version) (string, error) {
	var b bytes.Buffer
	name := norm.NFC.String(c.Text("file"))
	if name == "" {
		if err := x.fetch(fmt.Sprintf("a/%s/v/%d?as=markdown", id, v.Number), &b); err != nil {
			return "", err
		}
		name = v.Entry
	}
	f, err := v.File(name)
	if err != nil && c.Has("file") {
		return "", err
	}
	if strings.HasPrefix(f.Type, "image/") && f.Type != "image/svg+xml" && f.Size < 4<<20 {
		var data bytes.Buffer
		if err := x.fetch(filePath(id, v.Number, "files", name), &data); err != nil {
			return "", err
		}
		c.Set("image", base64.StdEncoding.EncodeToString(data.Bytes()))
		c.Set("type", f.Type)
		if b.Len() == 0 {
			return name + " is a picture", nil
		}
	} else if c.Has("file") {
		return x.words(id, v.Number, f)
	}
	return b.String(), nil
}
func difference(c *cli.Ctx, x client, item store.Item, v store.Version) (string, error) {
	n := c.Int("--since")
	if !c.Has("--since") {
		for _, a := range item.Versions {
			if a.Number < v.Number && a.Purged == "" {
				n = max(n, a.Number)
			}
		}
	}
	if n < 1 {
		return "", errors.New("no earlier version")
	}
	_, old, err := x.item(item.ID, n)
	if err != nil {
		return "", err
	}
	if len(old.Files)*len(v.Files) == 0 {
		return "", errors.New("a version was deleted")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s, v%d to v%d\n", item.Title, n, v.Number)
	for _, a := range item.Versions {
		if a.Number > n && a.Number <= v.Number {
			fmt.Fprintf(&b, "v%d by %s  %s\n", a.Number, a.By, a.Note)
		}
	}
	d := store.Compare(n, old.Files, v.Files)
	for _, p := range d.Removed {
		fmt.Fprintln(&b, "removed", p)
	}
	for _, p := range d.Added {
		fmt.Fprintln(&b, "added", p)
	}
	if old.Recipe != v.Recipe {
		b.WriteString(web.LineChanges("recipe", old.Recipe, v.Recipe))
	}
	for _, p := range d.Changed {
		a, _ := old.File(p)
		z, _ := v.File(p)
		one, e := x.words(item.ID, n, a)
		two, e2 := x.words(item.ID, v.Number, z)
		if e != nil || e2 != nil || one == two {
			fmt.Fprintf(&b, "changed %s (%d to %d bytes)\n", p, a.Size, z.Size)
		} else {
			b.WriteString(web.LineChanges(p, one, two))
		}
	}
	return b.String(), nil
}
func download(c *cli.Ctx, x client, id string, v store.Version) error {
	var files []store.File
	for _, f := range v.Files {
		if c.Has("--hidden") || !hidden.MatchString(f.Path) {
			files = append(files, f)
		}
	}
	if len(files) == 0 {
		return errors.New("no visible files remain")
	}
	to := expand(c, c.Text("--output"))
	if to == "-" {
		f := files[0]
		for _, a := range files {
			if a.Path == v.Entry {
				f = a
			}
		}
		w := c.Out
		if c.JSON {
			w = c.Raw()
		}
		return x.fetch(filePath(id, v.Number, "files", f.Path), w)
	}
	single := len(files) == 1
	if to == "" {
		to = id
		if single {
			to = filepath.Base(files[0].Path)
		}
	} else if st, e := os.Stat(to); single && e == nil && st.IsDir() {
		to = filepath.Join(to, filepath.Base(files[0].Path))
	}
	if _, e := os.Lstat(to); !errors.Is(e, os.ErrNotExist) && !c.Has("--force") {
		return cli.Fix("destination_exists", "destination exists. Choose a different path or replace the files", fmt.Sprintf("lynk artifact get %s/v/%d -o PATH --force", id, v.Number), true)
	}
	dir := to
	if single {
		dir = filepath.Dir(to)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var paths []string
	for _, f := range files {
		p := f.Path
		if single {
			p = filepath.Base(to)
		}
		if err := root.MkdirAll(filepath.Dir(p), 0700); err != nil {
			return err
		}
		tmp := ".lynk-" + store.NewID()
		t, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		h := sha256.New()
		err = x.fetch(filePath(id, v.Number, "files", f.Path), io.MultiWriter(t, h))
		err = errors.Join(err, t.Close())
		if err == nil && fmt.Sprintf("sha256:%x", h.Sum(nil)) != f.Digest {
			err = errors.New("file arrived damaged")
		}
		if err == nil {
			err = root.Rename(tmp, p)
		}
		if err != nil {
			root.Remove(tmp)
			return err
		}
		paths = append(paths, filepath.Join(dir, p))
	}
	c.Set("files", paths)
	c.Set("path", to)
	c.Set("version", v.Number)
	c.Set("version_link", v.Link)
	c.Say("%s", to)
	return nil
}
