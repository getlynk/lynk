package t3

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/node"
)

var settleWait = 2 * time.Second

func StartThread(ctx context.Context, n *node.Node, t Thread) (Running, error) {
	if t.Dir == "" {
		t.Dir = n.Data("threads")
		if err := os.MkdirAll(t.Dir, 0700); err != nil {
			return Running{}, err
		}
		if e := SaveProject(ctx, n, Project{Dir: t.Dir, Title: "LYNK"}); e != nil {
			return Running{}, e
		}
	}
	args := []string{"thread", "start", "--json"}
	if t.Schema != "" {
		args = append(args, "--output-schema", t.Schema)
	}
	if t.Title != "" {
		args = append(args, "--title", t.Title)
	}
	if t.Worktree {
		if t.Base == "" {
			t.Base = "HEAD"
		}
		args = append(args, "--worktree", t.Base)
	} else {
		args = append(args, "--local")
	}
	if t.Model != "" {
		p, m, ok := strings.Cut(t.Model, "/")
		if !ok || p == "" || m == "" {
			return Running{}, errors.New("use PROVIDER/MODEL")
		}
		args = append(args, "--provider", p, "--model", m)
	}
	if t.Notice {
		t.Prompt = "Notification only. Reply with OK and take no action.\n" + t.Prompt
	}
	args = append(args, filepath.Clean(t.Dir), "-")
	b, e := run(ctx, n, t.Prompt, args...)
	if e != nil && !t.Worktree && strings.Contains(e.Error(), "--local") { // T3 up to 0.1.18 always works in the folder itself
		b, e = run(ctx, n, t.Prompt, slices.DeleteFunc(args, func(a string) bool { return a == "--local" })...)
	}
	if e != nil {
		return Running{}, e
	}
	var x struct{ ThreadID, Link, WorktreePath, RunID string }
	if json.Unmarshal(b, &x) != nil || x.ThreadID == "" {
		return Running{}, ErrChanged
	}
	if x.WorktreePath != "" {
		t.Dir = x.WorktreePath
	}
	r := Running{ID: x.ThreadID, RunID: x.RunID, Title: t.Title, Link: x.Link, Dir: t.Dir, Since: time.Now()}
	if r.Link == "" {
		r.Link = threadLink(environment(n), r.ID)
	}
	if t.Notice { // T3 settles a thread only after the answer. The message has arrived either way.
		for range 8 {
			if _, e = run(ctx, n, "", "thread", "settle", r.ID); e == nil || ctx.Err() != nil {
				break
			}
			time.Sleep(settleWait)
		}
	}
	return r, nil
}

func Send(ctx context.Context, n *node.Node, thread, text string) error {
	_, err := run(ctx, n, text, "thread", "send", thread, "-")
	return err
}

type pairing struct{ URL, Credential string }

func pair(ctx context.Context, n *node.Node) (pairing, error) {
	var p pairing
	b, e := run(ctx, n, "", "mcp", "url", "--json")
	if e == nil {
		_ = json.Unmarshal(b, &p)
	}
	u, e := url.Parse(p.URL)
	if e != nil || u.Scheme != "https" || u.Host == "" {
		if n.Me().Host == "" {
			return p, ErrNone
		}
		p.URL = "https://" + n.Me().Host + ":8443" // T3 has no address of its own: the gateway of LYNK shows it there
	} else {
		p.URL = "https://" + u.Host
	}
	b, e = run(ctx, n, "", "auth", "pairing", "create", "--ttl", "2m", "--json")
	if e != nil {
		return pairing{}, e
	}
	if json.Unmarshal(b, &p) != nil || p.Credential == "" {
		return pairing{}, ErrChanged
	}
	return p, nil
}

func accept(ctx context.Context, n *node.Node, p pairing) error {
	if len(strings.Fields(p.URL+" "+p.Credential)) != 2 || strings.ContainsAny(p.URL+p.Credential, "\r\n\t ") {
		return ErrChanged
	}
	_, e := run(ctx, n, p.URL+" "+p.Credential+"\n", "environment", "link", "--access", "full-access", "--from", "-")
	return e
}

// Register installs the reciprocal half of Link on the authenticated peer mux.
func Register(d *node.Daemon) {
	d.Mux.HandleFunc("GET /t3/link", func(w http.ResponseWriter, r *http.Request) {
		known, e := Linked(r.Context(), d.Node)
		if e != nil {
			http.Error(w, "check T3 on this machine", 503)
			return
		}
		node.Reply(w, known[r.Header.Get("X-Lynk-From")])
	})
	d.Mux.HandleFunc("POST /t3/link", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Offer *pairing
			Want  bool
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req) != nil {
			http.Error(w, "bad link request", 400)
			return
		}
		known, e := Linked(r.Context(), d.Node)
		if e == nil && req.Offer != nil && !known[r.Header.Get("X-Lynk-From")] {
			e = accept(r.Context(), d.Node, *req.Offer)
		}
		var answer pairing
		if e == nil && req.Want {
			answer, e = pair(r.Context(), d.Node)
		}
		if e != nil {
			http.Error(w, "check T3 on this machine", 503)
			return
		}
		node.Reply(w, answer)
	})
}

func Link(ctx context.Context, n *node.Node, machine string) error {
	if _, e := n.Find(machine); e != nil {
		return e
	}
	if machine == n.Name {
		return nil
	}
	known, e := Linked(ctx, n)
	if e != nil {
		return e
	}
	var linked bool
	if e = n.JSON(ctx, machine, "GET", "/t3/link", nil, &linked); e != nil {
		return e
	}
	if known[machine] && linked {
		return nil
	}
	var offer *pairing
	if !linked {
		p, e := pair(ctx, n)
		if e != nil {
			return e
		}
		offer = &p
	}
	var answer pairing
	if e = n.JSON(ctx, machine, "POST", "/t3/link", map[string]any{"offer": offer, "want": !known[machine]}, &answer); e != nil {
		return e
	}
	if !known[machine] {
		return accept(ctx, n, answer)
	}
	return nil
}

func threadLink(env, id string) string {
	if env == "" {
		return "t3-thread://v1/" + url.PathEscape(id)
	}
	return "t3-thread://v2/" + url.PathEscape(env) + "/" + url.PathEscape(id)
}
