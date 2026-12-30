package simulator

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/node"
)

// Ask says what somebody needs.
type Ask struct {
	Name   string    `json:"name"`
	Device string    `json:"device,omitempty"` // "iPhone Duo", or "iPad" for any
	System string    `json:"system,omitempty"` // "27" or "27.3"
	Hours  int       `json:"hours"`
	On     string    `json:"on,omitempty"` // only this machine
	By     string    `json:"by"`
	Thread Thread    `json:"thread,omitzero"`
	Share  bool      `json:"share,omitempty"` // also when it is there for another thread
	Since  time.Time `json:"since,omitzero"`  // on the clock of the hub
}

// Thread is the one in T3 Code that a simulator is for. None for a person.
type Thread struct {
	ID      string `json:"id"`
	Title   string `json:"title,omitempty"`
	Link    string `json:"link,omitempty"`
	Machine string `json:"machine"` // where it runs
}

// other refuses a name that is there for somebody else, so that two tasks never share a simulator by accident.
func (a Ask) other(t Thread, by string) error {
	if a.Share || a.Thread.ID == t.ID {
		return nil
	}
	return node.Fix("already_exists", a.Name+" is there already, for "+cmp.Or(t.Title, by)+". Take another name, or add --share to use it together", "lynk simulator list", false)
}

// Held is a simulator that LYNK made for somebody, until then.
type Held struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Machine string    `json:"machine"`
	Device  string    `json:"device"`
	System  string    `json:"system"`
	By      string    `json:"by"`
	Thread  Thread    `json:"thread,omitzero"`
	Asked   time.Time `json:"asked"`          // the last time somebody wanted it
	Until   time.Time `json:"until"`          // none when it is about to be deleted
	Kept    bool      `json:"kept,omitempty"` // somebody chose how long, so it does not go with its thread
}

// Told is what a Mac can make and has made, and on the hub who waits.
type Told struct {
	Systems map[string][]string `json:"systems,omitempty"` // a version of iOS and its devices, the usual one first
	Held    []Held              `json:"held,omitempty"`
	Waiting []Waiting           `json:"waiting,omitempty"`
}

// pick finds the newest system with that device.
func pick(systems map[string][]string, device, system string) (string, string, error) {
	var versions []string
	for v := range systems {
		if system == "" || v == system || strings.HasPrefix(v, system+".") {
			versions = append(versions, v)
		}
	}
	slices.SortFunc(versions, func(a, b string) int { return -versionOrder(a, b) })
	for _, v := range versions {
		for _, d := range systems[v] {
			if device == "" || strings.EqualFold(d, device) || strings.HasPrefix(strings.ToLower(d), strings.ToLower(device)+" ") && !strings.Contains(device, " ") {
				return v, d, nil
			}
		}
	}
	want := cmp.Or(device, "a simulator")
	if system != "" {
		want += " with iOS " + system
	}
	return "", "", errors.New("has no " + strings.TrimPrefix(want, "a "))
}

func versionOrder(a, b string) int {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(x), len(y)) {
		if c := cmp.Or(cmp.Compare(len(x[i]), len(y[i])), strings.Compare(x[i], y[i])); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(x), len(y))
}

// grace is how long a simulator stays after its thread was finished.
const grace = 10 * time.Minute

// shelf has the simulators that LYNK made on this Mac. It never touches another one.
type shelf struct {
	mac
	path string
	name string // of this machine
	used func(id string) bool
	over func(context.Context, Thread) time.Time // when it was finished

	making sync.Mutex // so that two asks for a name get the same one
	mu     sync.Mutex
	held   []Held
}

func openShelf(n *node.Node, m mac, used func(string) bool, over func(context.Context, Thread) time.Time) (*shelf, error) {
	s := &shelf{mac: m, path: n.State("simulators.json"), name: n.Name, used: used, over: over}
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	} else if err != nil {
		return nil, err
	}
	return s, json.Unmarshal(b, &s.held)
}

func (s *shelf) list() []Held {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.held), func(h Held) bool { return h.Until.IsZero() })
}

// change saves first, so that no simulator is forgotten.
func (s *shelf) change(f func([]Held) []Held) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := f(slices.Clone(s.held))
	if err := node.WriteJSON(s.path, next); err != nil {
		return err
	}
	s.held = next
	return nil
}

// find takes a name or an ID.
func (s *shelf) find(name string) (Held, bool) {
	for _, h := range s.list() {
		if h.Name == name || h.ID == name {
			return h, true
		}
	}
	return Held{}, false
}

// keep changes for how long somebody has it.
func (s *shelf) keep(name string, change func(*Held)) (h Held, err error) {
	err = s.change(func(all []Held) []Held {
		for i, x := range all {
			if x.Name == name && !x.Until.IsZero() {
				change(&all[i])
				all[i].Asked = time.Now()
				h = all[i]
			}
		}
		return all
	})
	if err == nil && h.ID == "" {
		err = missing(name)
	}
	return h, err
}

func (s *shelf) make(ctx context.Context, a Ask) (Held, error) {
	h, made, err := s.get(ctx, a)
	if err != nil {
		return Held{}, err
	}
	if err := s.boot(ctx, h.ID); err != nil {
		if made {
			err = errors.Join(err, s.drop(context.WithoutCancel(ctx), h.ID, nil))
		}
		return Held{}, err
	}
	return h, nil
}

// get finds the one with this name or makes it.
func (s *shelf) get(ctx context.Context, a Ask) (h Held, made bool, err error) {
	s.making.Lock()
	defer s.making.Unlock()
	until := time.Now().Add(time.Duration(a.Hours) * time.Hour)
	if h, ok := s.find(a.Name); ok {
		if err := a.other(h.Thread, h.By); err != nil {
			return h, false, err
		}
		if _, _, err := pick(map[string][]string{h.System: {h.Device}}, a.Device, a.System); err != nil || a.On != "" && a.On != s.name {
			return h, false, node.Fix("already_exists", fmt.Sprintf("%s is there already, as %s with iOS %s on %s", h.Name, h.Device, h.System, h.Machine), "lynk simulator list", false)
		}
		h, err = s.keep(a.Name, func(h *Held) {
			if until.After(h.Until) {
				h.Until = until
			}
		})
		return h, false, err
	}
	systems, err := s.systems(ctx)
	if err != nil {
		return h, false, err
	}
	system, device, err := pick(systems, a.Device, a.System)
	if err != nil {
		return h, false, fmt.Errorf("%s %w", s.name, err)
	}
	ctx = context.WithoutCancel(ctx) // one that is half made has no ID here, and nobody would delete it
	id, err := s.create(ctx, a.Name, device, system)
	if err != nil {
		return h, false, err
	}
	h = Held{ID: id, Name: a.Name, Machine: s.name, Device: device, System: system, By: a.By, Thread: a.Thread, Asked: time.Now(), Until: until}
	if err := s.change(func(all []Held) []Held { return append(all, h) }); err != nil {
		return h, false, errors.Join(err, s.remove(ctx, id))
	}
	return h, true, nil
}

// drop takes it from whoever has it, unless `still` says that it stays, and deletes it. If that fails, tidy
// tries again.
func (s *shelf) drop(ctx context.Context, id string, still func(Held) bool) error {
	going := false
	err := s.change(func(all []Held) []Held {
		for i, h := range all {
			if h.ID == id && (h.Until.IsZero() || still == nil || !still(h)) {
				all[i].Until = time.Time{}
				going = true
			}
		}
		return all
	})
	if err != nil || !going {
		return err
	}
	if err := s.remove(ctx, id); err != nil {
		return err
	}
	return s.forget(id)
}

func (s *shelf) forget(id string) error {
	return s.change(func(all []Held) []Held {
		return slices.DeleteFunc(all, func(h Held) bool { return h.ID == id })
	})
}

// tidy deletes what nobody needs any more, and forgets what somebody else deleted.
func (s *shelf) tidy(ctx context.Context) error {
	s.mu.Lock()
	all := slices.Clone(s.held)
	s.mu.Unlock()
	if len(all) == 0 {
		return nil
	}
	there, err := s.exists(ctx)
	if err != nil {
		return err
	}
	var failed []error
	for _, h := range all {
		if !there[h.ID] {
			failed = append(failed, s.forget(h.ID))
			continue
		}
		var over time.Time
		if h.Thread.ID != "" {
			over = s.over(ctx, h.Thread)
		}
		failed = append(failed, s.drop(ctx, h.ID, func(h Held) bool {
			// It goes with its thread, unless somebody wanted it after that. A thread can also go on.
			done := !over.IsZero() && time.Since(over) > grace && h.Asked.Before(over) && !h.Kept
			return time.Now().Before(h.Until) && !done || s.used(h.ID)
		}))
	}
	return errors.Join(failed...)
}
