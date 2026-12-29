package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/artifact/store"
)

// What LYNK's interface asks for: one artifact with its history, what a version changed, and what is waiting. The interface
// itself is in ../../../web.

// makeAgain is what the button "Update" asks for.
const makeAgain = "Something this was made from has changed. Make it again from how things are now."

// asked is a request as people see it.
type asked struct {
	ID       string `json:"id"`
	Item     string `json:"item"`
	Title    string `json:"title"`
	Text     string `json:"text"`
	By       string `json:"by"`
	Yours    bool   `json:"yours"`
	At       string `json:"at"`
	Changed  string `json:"changed_at"`
	Version  int    `json:"version"`
	State    string `json:"state"`
	Waiting  bool   `json:"waiting"`
	Stuck    bool   `json:"stuck,omitempty"`
	How      string `json:"how"` // what became of it, in words
	Answered int    `json:"answered_in,omitempty"`
}

func inWordsOf(a store.Ask) asked {
	out := asked{ID: a.ID, Item: a.Item, Title: a.Title, Text: a.Text, By: a.By, Yours: a.Yours, At: a.At, Changed: a.Changed, Version: a.Version, State: a.State, Stuck: a.Stuck, Answered: a.Answered,
		Waiting: a.State == "open" || a.State == "taken"}
	if a.Text == makeAgain {
		out.Text = "Bring it up to date"
	}
	switch {
	case a.State == "open" && a.Stuck:
		out.How = "No agent has picked it up. Is a machine on that can?"
	case a.State == "open":
		out.How = "Waiting for an agent"
	case a.State == "taken" && a.Stuck:
		out.How = "An agent on " + a.TakenBy + " took it, and nothing happened for a while"
	case a.State == "taken":
		out.How = "An agent on " + a.TakenBy + " is on it"
	case a.State == "declined":
		out.How = "Not done"
	default:
		out.How = "Done"
	}
	if a.Answer != "" && !out.Waiting {
		out.How += ": " + a.Answer
	}
	return out
}

func inWordsOfAll(asks []store.Ask) []asked {
	out := []asked{}
	for _, a := range asks {
		out = append(out, inWordsOf(a))
	}
	return out
}

// waiting is what there is for a person: what is new to them, what agents are doing for them, and what is out of date.
func (s *Server) waiting(w http.ResponseWriter, r *http.Request, who store.Who) error {
	now, err := s.Store.Now(r.Context(), who.Space) // first, so that nothing is missed
	asks, err2 := s.Store.Asks(r.Context(), who, "waiting", "")
	found, err3 := s.Store.News(r.Context(), who)
	old, err4 := s.Store.Outdated(r.Context(), who.Space)
	recent, err5 := s.Store.Recent(r.Context(), who)
	if err := errors.Join(err, err2, err3, err4, err5); err != nil {
		return err
	}
	type news struct {
		ID   string `json:"id"`
		Seen int    `json:"seen"` // the newest version they know
		Note string `json:"note,omitempty"`
		Ask  *asked `json:"ask,omitempty"` // what they had asked for, if this answers it
	}
	type outdated struct {
		ID  string `json:"id"`
		Why string `json:"why,omitempty"` // the name of what changed
	}
	fresh, stale, busy := []news{}, []outdated{}, map[string]bool{}
	for _, n := range found {
		x := news{ID: n.ID, Seen: n.Seen, Note: n.Note}
		if n.Ask != nil {
			a := inWordsOf(*n.Ask)
			x.Ask = &a
		}
		fresh = append(fresh, x)
	}
	for _, a := range asks {
		busy[a.Item] = true
	}
	for _, i := range old {
		if busy[i.ID] {
			continue
		}
		full, err := s.Store.Item(r.Context(), who.Space, i.ID, 0)
		if err != nil {
			return err
		}
		x := outdated{ID: i.ID}
		if v, err := full.Get(0); err == nil {
			if n := slices.IndexFunc(v.Sources, func(src store.Source) bool { return src.Changed }); n >= 0 {
				x.Why = v.Sources[n].Name
			}
		}
		stale = append(stale, x)
	}
	return reply(w, map[string]any{"now": now, "you": who.Name, "may_ask": true, "recent": recent, "news": fresh, "asks": inWordsOfAll(asks), "outdated": stale})
}

// inHistory is one version in the list of them.
type inHistory struct {
	Version int    `json:"version"`
	Created string `json:"created_at"`
	Note    string `json:"note,omitempty"`
	By      string `json:"by"`
	Purged  string `json:"purged_at,omitempty"`
}

// view is everything the interface shows about an artifact, except what a version changed. With look=1, the person has seen
// it, and `seen` is the newest version they knew before.
func (s *Server) view(w http.ResponseWriter, r *http.Request, who store.Who) error {
	now, err := s.Store.Now(r.Context(), who.Space)
	if err != nil {
		return err
	}
	item, v, err := s.shown(r, who)
	if err != nil {
		return err
	}
	st, err := s.stage(item, v, r.FormValue("file"))
	if err != nil {
		return err
	}
	asks, err := s.Store.Asks(r.Context(), who, "", item.ID)
	if err != nil {
		return err
	}
	seen := 0
	if r.FormValue("look") != "" {
		if err := s.Store.Record(r.Context(), who, "open", item.ID, v.Number, nil); err != nil {
			return err
		}
		if v.Number == item.Latest {
			before, err := s.Store.Look(r.Context(), who, item.ID, v.Number)
			if err != nil {
				return err
			}
			if old, err := item.Get(before.Version); before.Version > 0 && before.Version < v.Number && err == nil && old.Purged == "" {
				seen = before.Version
			}
		}
	}
	versions := []inHistory{}
	for _, x := range item.Versions {
		versions = append(versions, inHistory{x.Number, x.Created, x.Note, maker(x), x.Purged})
	}
	return reply(w, map[string]any{"now": now, "id": item.ID, "title": item.Title, "link": item.Link, "latest": item.Latest, "version": v.Number, "seen": seen, "outdated": item.Outdated, "may_ask": true,
		"by": maker(v), "created_at": v.Created, "size": v.Size, "recipe": v.Recipe, "files": v.Files, "sources": v.Sources, "stage": st, "versions": versions, "asks": inWordsOfAll(asks)})
}

const mostFiles = 30 // names of files that changed

// few keeps the first files that changed.
func few(c *store.Changes) *store.Changes {
	left := mostFiles
	cut := func(list []string) []string {
		list = list[:min(len(list), left)]
		left -= len(list)
		return list
	}
	return &store.Changes{Since: c.Since, Changed: cut(c.Changed), Added: cut(c.Added), Removed: cut(c.Removed), Same: c.Same}
}

// changed is what a version changed, for the history.
type changed struct {
	Version   int            `json:"version"`
	Since     int            `json:"since,omitempty"`  // which one it is compared with
	Before    int            `json:"before,omitempty"` // which one it would be compared with if nobody asked for another
	File      string         `json:"file,omitempty"`
	Missing   string         `json:"missing,omitempty"` // a file that someone looks at and this version doesn't have
	Say       string         `json:"say,omitempty"`     // when there is nothing to list
	What      *Difference    `json:"what,omitempty"`
	Files     *store.Changes `json:"files,omitempty"`
	MoreFiles int            `json:"more_files,omitempty"`
	Clean     stage          `json:"clean"`
	Marked    *stage         `json:"marked,omitempty"` // the same with what changed marked in it
}

func (s *Server) changes(w http.ResponseWriter, r *http.Request, who store.Who) error {
	item, v, err := s.shown(r, who)
	if err != nil {
		return err
	}
	out := changed{Version: v.Number, File: r.FormValue("file")}
	if _, err := v.File(out.File); out.File != "" && err != nil { // someone looks at one file and steps to a version without it
		out.File, out.Missing = "", out.File
	}
	if out.Clean, err = s.stage(item, v, out.File); err != nil {
		return err
	}
	if out.Since, err = number(r, "since", 0, 1, 1<<40); err != nil {
		return err
	}
	if v.Changes != nil {
		out.Before = v.Changes.Since
	}
	if out.Since == 0 {
		out.Since = out.Before
	}
	if out.Since >= v.Number {
		out.Since = 0
	} else if old, err := item.Get(out.Since); out.Since > 0 && (err != nil || old.Purged != "") { // gone, so the one before it that is left
		out.Since = out.Before
	}
	if out.Since == 0 {
		out.Say = "There is nothing left to compare it with."
		if v.Number == item.Versions[len(item.Versions)-1].Number {
			out.Say = "The first version."
		}
		return reply(w, out)
	}
	before, err := s.Store.Item(r.Context(), who.Space, item.ID, out.Since)
	if err != nil {
		return err
	}
	old, err := before.Get(out.Since)
	if err != nil {
		return err
	}
	several := len(v.Files) > 1 || len(old.Files) > 1
	told := map[string]bool{} // the digests of files whose changes are listed already
	if f, err := v.File(out.Clean.Name); err == nil {
		marked := out.Clean
		marked.Since = out.Since
		switch was, ok := counterpart(old, v, f); {
		case !ok:
			out.Say = "This file is new."
		case was.Digest == f.Digest && (len(v.Files) == 1 || how(f) != "page" && how(f) != "markdown"): // else a picture in it may be another
			if !several {
				out.Say = "Nothing in it changed."
			}
		case out.Clean.How == "image" && (how(was) == "image" || familyOf(was) == photo):
			marked.How, marked.Was = "beside", s.contentPath(item.Space, item.ID, out.Since)+escape(was.Path)
			if familyOf(was) == photo {
				marked.Was += "?as=picture"
			}
			out.Marked, out.Say = &marked, "The picture is different."
		default:
			d, ok, err := s.difference(r.Context(), item, old, v, was, f)
			if errors.Is(err, errNotReady) {
				out.Say = err.Error()
				break
			} else if err != nil {
				return err
			}
			if !ok {
				why := "This kind of file can't be compared here"
				if k := familyOf(f); k == table {
					why = "This is too large to compare here"
				} else if (k == paper || k == sheets) && s.Made.On() {
					why = "One of these versions can't be read here"
				}
				out.Say = why + ". It has " + size(f.Size) + " now, and had " + size(was.Size) + "."
				break
			}
			if d.Any() {
				out.What, told[f.Digest] = &d, true
			} else if !several {
				out.Say = "Only things that can't be seen changed in it."
			}
			for _, p := range d.Pictures {
				told[p.key] = true
			}
			if d.page != nil {
				marked.How, marked.Page, marked.Src = "marked", how(f) == "page" && familyOf(f) == other, s.contentPath(item.Space, item.ID, v.Number, out.Since)+escape(f.Path)+"?as=marked"
				out.Marked = &marked
			}
		}
	}
	if several { // the other files that changed
		all := store.Compare(out.Since, old.Files, v.Files)
		all.Changed = slices.DeleteFunc(all.Changed, func(path string) bool { f, _ := v.File(path); return told[f.Digest] })
		if n := len(all.Added) + len(all.Changed) + len(all.Removed); n > 0 {
			out.Files, out.MoreFiles = few(all), max(0, n-mostFiles)
		}
	}
	return reply(w, out)
}

// back publishes an old version again as the newest. Nothing is lost by it, so whoever may ask for changes may do it.
func (s *Server) back(w http.ResponseWriter, r *http.Request, who store.Who) error {
	var in struct {
		Version int `json:"version"`
	}
	if err := read(w, r, &in); err != nil {
		return err
	}
	if in.Version < 1 {
		return store.Bad("say which version")
	}
	out, _, err := s.Store.Publish(r.Context(), who, r.PathValue("id"), store.Draft{Back: in.Version})
	if err != nil {
		return err
	}
	if _, err := s.Store.Look(r.Context(), who, out.ID, out.Latest); err != nil {
		return err
	}
	return reply(w, map[string]any{"version": out.Latest})
}

// maker says who made a version, from what its program said about itself.
func maker(v store.Version) string {
	if v.Brought != "" {
		by := v.Brought
		v.Brought = ""
		return maker(v) + ", brought back by " + by
	}
	var m map[string]string
	json.Unmarshal(v.MadeWith, &m)
	tool := m["tool"]
	if name := map[string]string{"claude-code": "Claude", "codex": "Codex", "antigravity": "Antigravity", "cursor": "Cursor"}[tool]; name != "" {
		tool = name
	}
	if tool == "" || tool == v.By { // a person did it here
		return v.By
	}
	return tool + " on " + v.By
}

func day(at string) string {
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return at
	}
	return strings.TrimSpace(t.UTC().Format("2 Jan 2006"))
}
