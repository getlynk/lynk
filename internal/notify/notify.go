// Package notify reaches a person, and has an agent look when something fails.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/t3"
)

type Message struct {
	Title string `json:"title"`
	Text  string `json:"text,omitempty"`
	Link  string `json:"link,omitempty"`
	Again bool   `json:"again,omitempty"` // even if the same title went out in the last hour
}

// Trouble is something that failed and that a person should know of, once until it works again.
type Trouble struct {
	Rules   string `json:"rules,omitempty"` // Only LYNK constants may fill this field.
	Key     string // what it is about, such as cron/NAME
	Run     string
	Show    string // command to inspect outside output
	Title   string
	Log     string // what it printed last
	Readme  string // what the owner wrote about it
	Project string // where an agent can look and repair
	Do      string // tell (an agent explains), fix (it may also repair), nothing
}

var saveHistory = node.WriteJSON
var startThread = t3.StartThread
var inProject = t3.InProject

var assignment = regexp.MustCompile(`(?i)\b([a-z0-9_-]*_(?:key|token|secret|password)|password|passwd|secret|token|api[-_]?key|access[-_]?key|authorization)\b["']?[ \t]*[:=][ \t]*["']?(?:bearer[ \t]+|basic[ \t]+)?[^\s$"'&;]+`)
var sensitive = regexp.MustCompile(`(?i)` + strings.Join([]string{
	assignment.String(),
	`(?:--(?:password|passwd|secret|token|api-key)|bearer)[ \t]+["']?[^\s$"'&;]+`,
	`[a-z][a-z0-9+.-]*://[^/\s:@]*:[^/\s@]+@`,
	`(?:sk_live_|sk_test_|rk_live_|rk_test_|sk-|sk_|rk_|gh[pousr]_|github_pat_|xox[baprs]-|xox|lynk_|AKIA|AIza|AGE-SECRET-KEY-|tskey-)[a-z0-9_-]{8,}`,
	`eyJ[a-z0-9_-]+\.[a-z0-9_-]+\.[a-z0-9_-]+`,
	`-----BEGIN [^\n]*PRIVATE KEY-----(?s:.*?)(?:-----END [^\n]*PRIVATE KEY-----|$)`,
}, "|"))

// CheckSecret identifies the location without disclosing the matched value.
func CheckSecret(kind, s string) error {
	loc := sensitive.FindStringIndex(s)
	if loc == nil {
		return nil
	}
	word := "credential"
	if match := assignment.FindStringSubmatch(s[loc[0]:loc[1]]); match != nil {
		word = match[1]
	}
	return fmt.Errorf("%s line %d looks like it contains a secret (%s). Use an env key and load it in the program", kind, 1+strings.Count(s[:loc[0]], "\n"), word)
}

// Redact masks common credential formats in messages, commands and output.
func Redact(s string) string { return sensitive.ReplaceAllString(s, "[redacted]") }

type record struct {
	Message
	At       time.Time `json:"at"`
	Sent     time.Time `json:"sent,omitzero"`
	Trouble  *Trouble  `json:"trouble,omitempty"`
	Pending  []string  `json:"pending,omitempty"`
	Channels []string  `json:"channels,omitempty"`
	Tried    time.Time `json:"tried,omitzero"`
	DoneT3   bool      `json:"done_t3,omitempty"`
}
type history struct {
	Entries []record
	Open    map[string]bool
	Starts  []time.Time `json:"starts,omitempty"`
	Agents  Told        `json:"agents,omitempty"`
}

// Calls come from the daemon, CLI and independent cron processes. Serialize
// delivery on this machine so a pending title can't be sent by two processes.
func transact(n *node.Node, fn func(*history, func() error) error) error {
	dir := n.State("phone")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(n.State("phone", "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	path := n.State("phone", "history.json")
	h := history{Open: map[string]bool{}}
	b, err := os.ReadFile(path)
	if err == nil {
		if err = json.Unmarshal(b, &h); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return fn(&h, func() error { return saveHistory(path, h) })
}

// Send tries every channel. A failed message stays in the local queue.
func Send(ctx context.Context, n *node.Node, m Message) error {
	_, err := enqueue(ctx, n, m, nil)
	return err
}

func Report(ctx context.Context, n *node.Node, t Trouble) error {
	if t.Do == "nothing" {
		return nil
	}
	if t.Key == "" {
		return errors.New("give the failure a key")
	}
	t.Log, t.Readme, t.Title = Redact(t.Log), Redact(t.Readme), Redact(t.Title)
	_, err := enqueue(ctx, n, Message{Title: t.Title, Text: t.Log}, &t)
	return err
}

func Solved(ctx context.Context, n *node.Node, key string) error {
	// History is replaced by rename. Most successful runs can skip the delivery lock.
	var current struct {
		Open   map[string]bool
		Agents Told
	}
	b, err := os.ReadFile(n.State("phone", "history.json"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = json.Unmarshal(b, &current); err != nil {
		return err
	}
	if !current.Open[key] && current.Agents.Current(key) == nil {
		return nil
	}

	return transact(n, func(h *history, save func() error) error {
		changed := h.Open[key]
		for i := range h.Agents {
			a := &h.Agents[i]
			if a.Key == key && !a.Solved {
				a.Solved = true
				changed = true
			}
		}
		if !changed {
			return nil
		}
		delete(h.Open, key)
		for i := range h.Entries {
			e := &h.Entries[i]
			if e.Trouble != nil && e.Trouble.Key == key {
				e.finishT3()
				e.Text = "Recovered before delivery."
			}
		}
		return save()
	})
}

func enqueue(ctx context.Context, n *node.Node, m Message, t *Trouble) (bool, error) {
	m.Title = Redact(strings.Join(strings.Fields(m.Title), " "))
	m.Text, m.Link = Redact(m.Text), Redact(m.Link)
	if m.Title == "" {
		return false, errors.New("give the message a title")
	}
	sent := false
	err := transact(n, func(h *history, save func() error) error {
		if t != nil {
			if h.Open[t.Key] {
				return nil
			}
			h.Open[t.Key] = true
			if a := h.Agents.Current(t.Key); a != nil && (a.Thread != "" || a.Why == timeout) && a.Run == t.Run {
				return save()
			}
			h.addAgent(n, *t)
		}
		now := time.Now()
		kept := h.Entries[:0]
		duplicate := false
		for i, e := range h.Entries {
			if t == nil && e.Title == m.Title && !m.Again && (e.Sent.IsZero() || now.Sub(e.Sent) < time.Hour) {
				duplicate = true
			}
			if i < 200 || len(e.Pending) > 0 || e.Sent.IsZero() || now.Sub(e.Sent) < time.Hour {
				kept = append(kept, e)
			}
		}
		h.Entries = kept
		if duplicate {
			return save()
		}
		h.Entries = append([]record{{Message: m, At: now, Trouble: t}}, kept...)
		first := save()
		sent = h.deliver(ctx, n, &h.Entries[0])
		if err := save(); err != nil {
			return errors.Join(first, err)
		}
		if !sent && h.Entries[0].DoneT3 {
			return errors.New(timeout)
		}
		if !sent && !h.waiting(t) {
			return errors.New("no channel worked. The message is saved and LYNK will try again")
		}
		return nil
	})
	return sent, err
}

func (h *history) deliver(ctx context.Context, n *node.Node, e *record) bool {
	e.Tried = time.Now()
	cfg := n.Settings().Network()
	ch := cfg.Notify
	text := strings.TrimSpace(e.Text + "\n" + e.Link)
	if text == "" {
		text = e.Title
	}
	type result struct {
		name string
		ok   bool
	}
	results := make(chan result, 3)
	count := 0
	for name, address := range map[string]string{"ntfy": ch.Ntfy, "webhook": ch.Webhook, "t3": "t3"} {
		if address == "" || name == "t3" && (e.DoneT3 || ch.T3 != nil && !*ch.T3) {
			continue
		}
		// If nothing worked, newly enabled channels can also carry the message.
		if len(e.Channels) > 0 && !slices.Contains(e.Pending, name) {
			continue
		}
		count++
		go func() {
			var ok bool
			if name == "t3" {
				ok = h.thread(ctx, n, e, text) == nil
			} else {
				ok = post(ctx, name, address, text, e.Message)
			}
			results <- result{name, ok}
		}()
	}
	e.Pending = nil
	for range count {
		r := <-results
		if r.ok {
			e.Channels = append(e.Channels, r.name)
		} else {
			e.Pending = append(e.Pending, r.name)
		}
	}
	if e.DoneT3 {
		e.finishT3()
	}
	if len(e.Channels) == 0 {
		return false
	}
	if e.Sent.IsZero() {
		e.Sent = time.Now()
	}
	if !slices.Contains(e.Pending, "t3") {
		e.Trouble = nil
	}
	return true
}

func post(ctx context.Context, channel, address, text string, m Message) bool {
	data, kind := []byte(text), "text/plain"
	if channel == "webhook" {
		data, _ = json.Marshal(m)
		kind = "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, "POST", address, bytes.NewReader(data))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", kind)
	if channel == "ntfy" {
		req.Header.Set("Title", m.Title)
		if m.Link != "" {
			req.Header.Set("Click", m.Link)
		}
	}
	resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode/100 == 2
}

func Start(d *node.Daemon) {
	var last, checked time.Time
	var agents Told
	d.Every("report agents", 2*time.Second, func(ctx context.Context) error {
		path := d.State("phone", "history.json")
		info, err := os.Stat(path)
		if os.IsNotExist(err) {
			last = time.Time{}
			agents = nil
			// Even an empty list tells peers that this machine reports agents.
			return d.Tell("agents", Told{})
		}
		if err != nil {
			return err
		}
		if !info.ModTime().Equal(last) {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			var h struct{ Agents Told }
			if err = json.Unmarshal(b, &h); err != nil {
				return err
			}
			last = info.ModTime()
			agents = append(Told{}, h.Agents...)
		} else if time.Since(checked) < 15*time.Second {
			return nil
		}
		// A thread can finish or resume without a change to the notification history.
		seen := map[string]bool{}
		for i := range agents {
			a := &agents[i]
			if !a.Solved && a.Thread != "" && !seen[a.Key] {
				a.Finished = a.finished(ctx, d.Node)
				seen[a.Key] = true
			}
		}
		checked = time.Now()
		return d.Tell("agents", agents)
	})

	d.Every("retry messages", time.Minute, func(ctx context.Context) error {
		return transact(d.Node, func(h *history, save func() error) error {
			var pending *record
			for i := range h.Entries {
				e := &h.Entries[i]
				if (e.Sent.IsZero() || len(e.Pending) > 0) && (pending == nil || e.Tried.Before(pending.Tried)) {
					pending = e
				}
			}
			if pending == nil || ctx.Err() != nil {
				return nil
			}
			if !h.deliver(ctx, d.Node, pending) && !pending.DoneT3 && !h.waiting(pending.Trouble) {
				return errors.Join(save(), node.Fix("notify_failed", "no channel worked", "lynk admin notify", false))
			}
			return save()
		})
	})
}
