package simulator

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

const (
	settled = time.Minute     // until the reports of a Mac show what a new one takes
	patient = 2 * time.Minute // without a word, who asked is gone
)

// pause is how long a Mac gets no other one after a start. A new simulator sets itself up for about a minute with all
// cores, and the reports show that a little late. From then on they say when the Mac can take the next one.
var pause = 30 * time.Second

// Waiting is an ask in the queue, and why it is still there.
type Waiting struct {
	Ask
	Why     string `json:"why,omitempty"`
	Machine string `json:"machine,omitempty"` // it starts there
}

type entry struct {
	Waiting
	seen   time.Time
	failed map[string]string  // machines that could not, and why
	stop   context.CancelFunc // while it starts
	news   chan struct{}      // closed when something changed
	held   *Held              // how it ended, when it is not in the queue any more
	err    error
}

// queue is on the hub. Whoever came first is served first, and each gets the machine with the most room, one with x86Sim before a Mac.
// It lives in memory: who waits keeps asking, and takes the old place again after a restart.
type queue struct {
	d      *node.Daemon
	choose func([]settings.Machine, map[string]node.Look, machine.Need) (machine.Choice, error)
	wake   chan struct{}

	mu       sync.Mutex
	entries  []*entry
	promised []*promise
}

// promise is room that the reports of a Mac do not show as taken yet.
type promise struct {
	machine string
	memory  int64
	until   time.Time // none while it starts
}

// answer has either what was asked for, or what it waits for.
type answer struct {
	Held   *Held     `json:"held,omitempty"`
	Since  time.Time `json:"since,omitzero"` // on the clock of the hub, for asking again
	Before int       `json:"before,omitempty"`
	Why    string    `json:"why,omitempty"`
	Start  string    `json:"start,omitempty"`
}

func told(l node.Look) (t Told, ok bool) { ok = l.Part("simulators", &t) && !l.Away; return }

// held finds a simulator on any Mac by its name.
func held(looks map[string]node.Look, name string) (Held, bool) {
	for _, l := range looks {
		t, _ := told(l)
		for _, h := range t.Held {
			if h.Name == name {
				return h, true
			}
		}
	}
	return Held{}, false
}

func (q *queue) serve(w http.ResponseWriter, r *http.Request) {
	var a Ask
	if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	out, err := q.ask(r.Context(), a)
	if err != nil {
		node.Reject(w, err, http.StatusBadRequest)
		return
	}
	node.Reply(w, out)
}

// ask joins the queue or keeps the place in it, and answers at news or after a while.
func (q *queue) ask(ctx context.Context, a Ask) (answer, error) {
	e, news, h, err := q.join(a)
	if err != nil {
		return answer{}, err
	}
	if h != nil { // make sure that it runs
		err := q.d.JSON(ctx, h.Machine, "POST", "/simulator/make", a, h)
		return answer{Held: h}, err
	}
	signal(q.wake)
	select {
	case <-ctx.Done():
	case <-news:
	case <-time.After(15 * time.Second):
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	e.seen = time.Now()
	if e.held != nil || e.err != nil {
		return answer{Held: e.held}, e.err
	}
	return answer{Since: e.Since, Before: max(0, slices.Index(q.entries, e)), Why: e.Why, Start: e.Machine}, nil
}

// join finds the place of this name in the queue or the simulator it has, or else gives it a place.
func (q *queue) join(a Ask) (*entry, chan struct{}, *Held, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, e := range q.entries {
		if e.Name != a.Name {
			continue
		}
		if err := a.other(e.Thread, e.By); err != nil {
			return nil, nil, nil, err
		}
		if e.Device != a.Device || e.System != a.System || e.On != a.On || e.Mac != a.Mac {
			return nil, nil, nil, node.Fix("already_exists", a.Name+" is in the queue already, and somebody asked for another device, system or machine", "lynk simulator list", false)
		}
		e.seen = time.Now()
		return e, e.news, nil, nil
	}
	if h, ok := held(q.d.Looks(), a.Name); ok {
		return nil, nil, &h, nil
	}
	// Nobody waits for what no machine here can ever do.
	if fit, why := q.fit(a, nil); len(fit) == 0 {
		text := "no machine here can run iOS simulators. A Mac needs Xcode with an iOS runtime, Linux needs x86Sim with one"
		if isAndroid(a.System) {
			text = "no machine here can run Android simulators. That needs Linux with KVM, Google's emulator and an x86_64 system image"
		}
		if len(why) > 0 {
			text = strings.Join(why, ", ")
		}
		return nil, nil, nil, node.Fix("simulator_unfit", text, "lynk machine list", false)
	}
	if a.Since.IsZero() {
		a.Since = time.Now()
	}
	e := &entry{Waiting: Waiting{Ask: a}, seen: time.Now(), failed: map[string]string{}, news: make(chan struct{})}
	q.entries = append(q.entries, e)
	slices.SortStableFunc(q.entries, func(a, b *entry) int { return a.Since.Compare(b.Since) })
	return e, e.news, nil, nil
}

// fit lists the Macs that can do it when they have room, and why the others cannot.
func (q *queue) fit(a Ask, failed map[string]string) (fit, why []string) {
	for _, m := range q.d.Settings().Machines() {
		var t Told
		l := q.d.Looks()[m.Name]
		if a.On != "" && a.On != m.Name || !l.Part("simulators", &t) || len(t.has(a)) == 0 {
			continue
		}
		if _, _, err := pick(t.has(a), a.Device, a.System); err != nil {
			why = append(why, m.Name+" "+err.Error())
		} else if m.Groups[a.kind().group] == "deny" {
			why = append(why, m.Name+" is turned off for "+map[string]string{"ios": "iOS", "android": "Android"}[a.kind().group])
		} else if a.Mac && t.X86Sim {
			why = append(why, m.Name+" is no Mac")
		} else if failed[m.Name] == "" {
			fit = append(fit, m.Name)
		}
	}
	return fit, why
}

func (e *entry) tell() { close(e.news); e.news = make(chan struct{}) }

// leave ends the wait. What starts at that moment goes again, see start.
func (q *queue) leave(e *entry, h *Held, err error) {
	q.entries = slices.DeleteFunc(q.entries, func(x *entry) bool { return x == e })
	e.held, e.err = h, err
	if e.stop != nil {
		e.stop()
	}
	close(e.news)
}

// step gives everyone a Mac who can have one now.
func (q *queue) step(ctx context.Context) {
	looks, ms := q.d.Looks(), q.d.Settings().Machines()
	q.mu.Lock()
	defer q.mu.Unlock()
	q.promised = slices.DeleteFunc(q.promised, func(p *promise) bool { return !p.until.IsZero() && time.Now().After(p.until) })
	for _, e := range slices.Clone(q.entries) {
		if time.Since(e.seen) > patient {
			q.leave(e, nil, errors.New("nobody asks for "+e.Name+" any more"))
			continue
		}
		if e.Machine != "" {
			continue
		}
		k, android := e.kind(), isAndroid(e.System)
		need := machine.Need{Group: k.group, Memory: k.takes + k.spare, Disk: 10 << 30, Free: k.cores, Only: e.On, Unfit: map[string]string{}, Taken: map[string]int64{}}
		for name, l := range looks {
			t, ok := told(l)
			if _, _, err := pick(t.has(e.Ask), e.Device, e.System); ok && err != nil || !ok && !l.Away {
				need.Unfit[name] = cmp.Or(err, errors.New("has not reported its simulators")).Error()
			}
			switch {
			case e.Mac && t.X86Sim:
				need.Unfit[name] = "is no Mac"
			case t.Full && !android && need.Unfit[name] == "":
				need.Unfit[name] = "runs as many simulators as it may"
			}
			if why := e.failed[name]; why != "" {
				need.Unfit[name] = why
			}
		}
		for _, p := range q.promised {
			need.Taken[p.machine] += p.memory
			if p.until.IsZero() || time.Until(p.until) > settled-pause {
				need.Unfit[p.machine] = cmp.Or(need.Unfit[p.machine], "just started another one")
			}
		}
		// x86Sim first, so that the Macs stay free for what needs them.
		first := need
		first.Unfit = maps.Clone(need.Unfit)
		for name, l := range looks {
			if t, _ := told(l); !t.X86Sim && !android {
				first.Unfit[name] = cmp.Or(first.Unfit[name], "is a Mac")
			}
		}
		choice, err := q.choose(ms, looks, first)
		if err != nil {
			choice, err = q.choose(ms, looks, need)
		}
		if err != nil {
			var why []string
			for _, o := range choice.Others {
				if t, _ := told(looks[o.Machine]); len(t.has(e.Ask)) > 0 && (e.On == "" || e.On == o.Machine) {
					why = append(why, o.Machine+": "+o.Why)
				}
			}
			if text := cmp.Or(strings.Join(why, ", "), err.Error()); text != e.Why {
				e.Why = text
				e.tell()
			}
			continue
		}
		e.Machine, e.Why = choice.Machine, choice.Why
		e.tell()
		p := &promise{machine: choice.Machine, memory: k.takes}
		q.promised = append(q.promised, p)
		ctx, stop := context.WithTimeout(ctx, 10*time.Minute)
		e.stop = stop
		go q.start(ctx, e, e.Ask, p)
	}
}

func (q *queue) start(ctx context.Context, e *entry, a Ask, p *promise) {
	defer e.stop()
	drop := func() { // only what was made for this ask, never one that was there before
		ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer stop()
		_ = q.d.JSON(ctx, p.machine, "POST", "/simulator/drop", leave{Name: a.Name, By: "the queue", Since: a.Since}, nil)
	}
	var h Held
	err := q.d.JSON(ctx, p.machine, "POST", "/simulator/make", a, &h)
	if err != nil {
		drop() // it may be only the answer that got lost
	}
	for end := time.Now().Add(5 * time.Second); err == nil && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if _, ok := held(q.d.Looks(), h.Name); ok { // from here on every command finds it
			break
		}
	}
	q.mu.Lock()
	wanted := slices.Contains(q.entries, e)
	p.until = time.Now()
	switch {
	case err == nil:
		p.until = p.until.Add(settled)
		if wanted {
			q.leave(e, &h, nil)
		}
	case wanted:
		// Another Mac may do. If there is none, this is what went wrong.
		e.failed[p.machine], e.Machine = "could not start one: "+err.Error(), ""
		if fit, _ := q.fit(a, e.failed); len(fit) == 0 {
			q.leave(e, nil, fmt.Errorf("%s could not start a simulator: %w", p.machine, err))
		} else {
			e.tell()
		}
	}
	q.mu.Unlock()
	if err == nil && !wanted {
		drop()
	}
	signal(q.wake)
}

func (q *queue) list() []Waiting {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []Waiting
	for _, e := range q.entries {
		out = append(out, e.Waiting)
	}
	return out
}

// cancel ends a wait. Who only shares it does not end it for the others.
func (q *queue) cancel(a Ask) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, e := range q.entries {
		if e.Name == a.Name && (!a.Share || a.Thread.ID == e.Thread.ID) {
			q.leave(e, nil, errors.New("the request for "+a.Name+" was withdrawn"))
			signal(q.wake)
			return true
		}
	}
	return false
}
