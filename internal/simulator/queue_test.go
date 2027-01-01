package simulator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

// rack is a pretend Mac: what it can run and what is on it.
type rack struct {
	mu      sync.Mutex
	systems map[string][]string
	booted  map[string]string // names by ID
	made    int
	removed int
	broken  bool
	slow    bool // boots until nobody waits for it
}

func (r *rack) mac() mac {
	return mac{
		adb:     func(id string) string { return "adb -s " + id },
		find:    func(_ context.Context, name string) (device, error) { return device{}, errors.New("not here") },
		systems: func(context.Context) (map[string][]string, error) { return r.systems, nil },
		create: func(_ context.Context, name, device, system string) (string, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.made++
			id := fmt.Sprintf("ID-%d", r.made)
			r.booted[id] = name
			return id, nil
		},
		boot: func(ctx context.Context, _ string) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.slow {
				r.mu.Unlock()
				<-ctx.Done()
				r.mu.Lock()
				return ctx.Err()
			}
			if r.broken {
				return errors.New("it does not boot")
			}
			return nil
		},
		remove: func(_ context.Context, id string) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			delete(r.booted, id)
			r.removed++
			return nil
		},
		exists: func(context.Context) (map[string]bool, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			all := map[string]bool{}
			for id := range r.booted {
				all[id] = true
			}
			return all, nil
		},
	}
}

func (r *rack) names() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Sorted(maps.Values(r.booted))
}

// farm has a hub without simulators and two Macs, each with room for so many.
type farm struct {
	*testnet.Net
	hub      *node.Daemon
	macs     map[string]*rack
	mu       sync.Mutex
	capacity map[string]int // what is left
	thread   string         // who runs the program
	taken    map[string]int64
}

func newFarm(t *testing.T) *farm {
	last := pause
	pause = 0
	t.Cleanup(func() { pause = last })
	f := &farm{Net: testnet.New(t, "hub", "air", "book"), capacity: map[string]int{"air": 2, "book": 1}, macs: map[string]*rack{
		"air":  {booted: map[string]string{"X": "Somebody's own"}, systems: map[string][]string{"26.5": {"iPhone 17 Pro", "iPad mini"}, "27.3": {"iPhone 18 Pro", "iPhone Duo"}}},
		"book": {booted: map[string]string{}, systems: map[string][]string{"26.5": {"iPhone 17 Pro"}, "Android 17.2": {"Pixel 10"}}},
	}}
	// The numbers of this computer do not matter here, only what the queue asks for.
	choose := func(_ []settings.Machine, _ map[string]node.Look, need machine.Need) (c machine.Choice, err error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		best := 0
		for _, name := range []string{"air", "book"} {
			r := f.macs[name]
			r.mu.Lock()
			free := f.capacity[name] + r.removed
			r.mu.Unlock()
			why := need.Unfit[name]
			switch {
			case need.Only != "" && need.Only != name:
				why = "another machine was requested"
			case why == "" && free <= 0:
				why = "too little free memory"
			}
			c.Others = append(c.Others, machine.Option{Machine: name, Why: why})
			if why == "" && free > best {
				best, c.Machine = free, name
			}
		}
		f.taken = need.Taken
		if c.Machine == "" {
			return c, errors.New("no machine fits")
		}
		f.capacity[c.Machine]--
		return c, err
	}
	f.hub = f.Start("hub", func(d *node.Daemon) { start(d, (&rack{}).mac(), choose) })
	for name, r := range f.macs {
		f.Start(name, func(d *node.Daemon) { start(d, r.mac(), choose) })
	}
	f.Wait("the reports of both Macs", func() bool {
		looks := f.hub.Looks()
		a, _ := told(looks["air"])
		b, _ := told(looks["book"])
		return len(a.Systems) == 2 && len(b.Systems) == 1
	})
	return f
}

// lynk runs the real program on a machine.
func (f *farm) lynk(on string, args ...string) (map[string]any, string, error) {
	ctx, cancel := context.WithTimeout(f.T.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, testnet.Program(f.T), append(append([]string{"simulator"}, args...), "--json")...)
	cmd.Env = []string{"HOME=" + f.Node[on].Home, "PATH=/usr/bin:/bin", "LYNK_BY=somebody", "T3CODE_THREAD_ID=" + f.thread}
	var out, notes bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &notes
	err := cmd.Run()
	var data map[string]any
	if out.Len() > 0 {
		if e := json.Unmarshal(out.Bytes(), &data); e != nil {
			f.T.Fatal(e, out.String())
		}
	}
	return data, notes.String() + out.String(), err
}

func (f *farm) add(args ...string) Held {
	f.T.Helper()
	data, text, err := f.lynk("book", append([]string{"add"}, args...)...)
	if err != nil {
		f.T.Fatal(err, text)
	}
	b, _ := json.Marshal(data["simulator"])
	var h Held
	_ = json.Unmarshal(b, &h)
	return h
}

func TestQueue(t *testing.T) {
	if testing.Short() {
		t.Skip("several machines")
	}
	f := newFarm(t)

	// The one with the most room, then the other one.
	if h := f.add("first"); h.Machine != "air" || h.Device != "iPhone 18 Pro" || h.System != "27.3" || h.By != "somebody" {
		t.Fatalf("%+v", h)
	}
	// Android only for who asks for it.
	if h := f.add("robot", "--android"); h.Machine != "book" || h.Device != "Pixel 10" || h.System != "Android 17.2" || h.ADB == "" {
		t.Fatalf("%+v", h)
	}
	if _, text, err := f.lynk("hub", "add", "robot"); err == nil || !strings.Contains(text, "already_exists") {
		t.Fatal(text)
	}
	if _, text, err := f.lynk("air", "rm", "robot"); err != nil {
		t.Fatal(text)
	}
	if h := f.add("second", "--device", "iphone 17 pro", "--on", "book"); h.Machine != "book" || h.System != "26.5" {
		t.Fatalf("%+v", h)
	}
	if h := f.add("third", "--device", "iPhone Duo"); h.Machine != "air" {
		t.Fatalf("%+v", h)
	}
	if h := f.add("first"); h.ID != "ID-1" {
		t.Fatalf("asking again made another one: %+v", h)
	}
	for _, other := range [][]string{{"--device", "iPad"}, {"--on", "book"}, {"--android"}} {
		if _, text, err := f.lynk("hub", append([]string{"add", "first"}, other...)...); err == nil || !strings.Contains(text, "already_exists") {
			t.Fatal(text)
		}
	}
	// Another thread neither gets nor deletes it by accident.
	f.thread = "another"
	for _, args := range [][]string{{"add", "first"}, {"rm", "first"}} {
		if _, text, err := f.lynk("hub", args...); err == nil || !strings.Contains(text, "there") || !strings.Contains(text, "for somebody") {
			t.Fatal(args, text)
		}
	}
	if _, text, err := f.lynk("hub", "keep", "first", "--hours", "1"); err == nil || !strings.Contains(text, "simulator_taken") {
		t.Fatal(text)
	}
	// It holds none for long.
	if _, text, err := f.lynk("hub", "add", "never", "--hours", "5"); err == nil || !strings.Contains(text, "at most 4 hours") {
		t.Fatal(text)
	}
	if h := f.add("first", "--share"); h.ID != "ID-1" || h.Thread.ID != "" {
		t.Fatalf("%+v", h)
	}
	f.thread = ""
	if _, text, err := f.lynk("hub", "keep", "first", "--hours", "72"); err != nil {
		t.Fatal(text)
	}
	for _, args := range [][]string{{"--device", "iPhone 4"}, {"--system", "12"}, {"--android", "--system", "12"}, {"--android", "--on", "air"}, {"--device", "iPhone Duo", "--on", "book"}} {
		if _, text, err := f.lynk("hub", append([]string{"add", "never"}, args...)...); err == nil || !strings.Contains(text, "simulator_unfit") {
			t.Fatal(args, text)
		}
	}

	// All full: they wait in order, and each learns when it is their turn.
	got := make(chan Held, 2)
	waits := func(n int) func() bool {
		return func() bool { t, _ := told(f.hub.Looks()["hub"]); return len(t.Waiting) == n }
	}
	go func() { got <- f.add("fourth") }()
	f.Wait("the fourth in the queue", waits(1))
	f.mu.Lock()
	one, robot := Ask{}.kind().takes, Ask{System: droid}.kind().takes
	if f.taken["air"] != 2*one || f.taken["book"] != one+robot { // the reports of the machines may not show yet who came and went
		t.Error(f.taken)
	}
	f.mu.Unlock()
	go func() { got <- f.add("fifth") }()
	f.Wait("the fifth in the queue", waits(2))
	data, text, err := f.lynk("air", "list")
	if err != nil || len(data["simulators"].([]any)) != 3 || !strings.Contains(text, "air: too little free memory, book: too little free memory") {
		t.Fatal(err, text)
	}
	if _, text, err := f.lynk("air", "rm", "second"); err != nil {
		t.Fatal(text)
	}
	if data, text, _ := f.lynk("air", "list"); strings.Contains(fmt.Sprint(data["simulators"]), "second") {
		t.Fatal("still listed: ", text)
	}
	if h := <-got; h.Name != "fourth" || h.Machine != "book" {
		t.Fatalf("%+v", h)
	}
	if _, text, err := f.lynk("air", "rm", "third"); err != nil {
		t.Fatal(text)
	}
	if h := <-got; h.Name != "fifth" || h.Machine != "air" {
		t.Fatalf("%+v", h)
	}

	// Nobody waits for ever, and who gives up leaves the queue.
	if _, text, err := f.lynk("air", "add", "sixth", "--wait", "0"); err == nil || !strings.Contains(text, "simulator_waiting") {
		t.Fatal(text)
	}
	f.Wait("an empty queue", waits(0))
	if _, text, err := f.lynk("air", "add", "sixth", "--wait", "0"); err == nil || !strings.Contains(text, "simulator_waiting") {
		t.Fatal("asking again after giving up: ", text)
	}
	if names := f.macs["air"].names(); !slices.Equal(names, []string{"Somebody's own", "fifth", "first"}) {
		t.Fatal(names)
	}
}

func TestBrokenMac(t *testing.T) {
	if testing.Short() {
		t.Skip("several machines")
	}
	f := newFarm(t)
	air := f.macs["air"]
	air.mu.Lock()
	air.broken = true
	air.mu.Unlock()
	if h := f.add("app"); h.Machine != "book" {
		t.Fatalf("%+v", h)
	}
	if names := f.macs["air"].names(); len(names) != 1 {
		t.Fatal("what did not start is still there:", names)
	}
	if _, text, err := f.lynk("hub", "add", "duo", "--device", "iPhone Duo"); err == nil || !strings.Contains(text, "it does not boot") {
		t.Fatal(text)
	}
}

func TestTakenBackWhileItStarts(t *testing.T) {
	if testing.Short() {
		t.Skip("several machines")
	}
	f := newFarm(t)
	air := f.macs["air"]
	slow := func(on bool) { air.mu.Lock(); defer air.mu.Unlock(); air.slow = on }
	slow(true)
	gone := make(chan string, 2)
	for range 2 { // two asks for one name are one request
		go func() { _, text, _ := f.lynk("book", "add", "app"); gone <- text }()
	}
	f.Wait("it to start", func() bool { return len(air.names()) == 2 })
	f.Wait("the page to show that it starts", func() bool { h, _ := held(f.hub.Looks(), "app"); return h.Starting })
	if data, text, err := f.lynk("air", "pass", "app"); err != nil || data["pass"].(map[string]any)["starting"] != true {
		t.Fatal(text)
	}
	if _, text, err := f.lynk("hub", "add", "app", "--device", "iPhone Duo"); err == nil || !strings.Contains(text, "already_exists") {
		t.Fatal(text)
	}
	if _, text, err := f.lynk("hub", "rm", "app"); err != nil {
		t.Fatal(text)
	}
	for range 2 {
		if text := <-gone; !strings.Contains(text, "withdrawn") {
			t.Fatal(text)
		}
	}
	f.Wait("it to be deleted", func() bool { return len(air.names()) == 1 })
	slow(false)
	if h := f.add("app"); h.Machine == "" {
		t.Fatal(h)
	}
	f.Wait("the page to show that it runs", func() bool { h, ok := held(f.hub.Looks(), "app"); return ok && !h.Starting })
	air.mu.Lock()
	defer air.mu.Unlock()
	if all := air.made + f.macs["book"].made; all != 2 {
		t.Fatal(all, "made for two requests")
	}
}

func TestTidy(t *testing.T) {
	r := &rack{booted: map[string]string{"X": "Somebody's own"}, systems: map[string][]string{"27.3": {"iPhone 18 Pro"}}}
	n := testnet.New(t, "one").Node["one"]
	watched, over := "ID-2", map[string]time.Time{}
	s, err := openShelf(n, r.mac(), func(id string) bool { return id == watched }, func(_ context.Context, t Thread) time.Time { return over[t.ID] })
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"old", "watched", "new", "gone"} {
		if _, err := s.make(t.Context(), Ask{Name: name, Hours: 1}); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-time.Minute)
	if err := s.change(func(all []Held) []Held { all[0].Until, all[1].Until = past, past; return all }); err != nil {
		t.Fatal(err)
	}
	delete(r.booted, "ID-4")                                        // somebody deleted it in Xcode
	if s, err = openShelf(n, r.mac(), s.used, s.over); err != nil { // after a restart
		t.Fatal(err)
	}
	if err := s.tidy(t.Context()); err != nil {
		t.Fatal(err)
	}
	if names := r.names(); !slices.Equal(names, []string{"Somebody's own", "new", "watched"}) || len(s.list()) != 2 {
		t.Fatal(names, s.list())
	}
	watched = ""
	look := s.exists
	s.exists = func(ctx context.Context) (map[string]bool, error) { // meanwhile somebody keeps it
		if _, err := s.keep("watched", func(h *Held) { h.Until = time.Now().Add(time.Hour) }); err != nil {
			t.Error(err)
		}
		return look(ctx)
	}
	if err := s.tidy(t.Context()); err != nil || len(s.list()) != 2 {
		t.Fatal(err, s.list())
	}
	s.exists = look
	remove := s.remove
	s.remove = func(context.Context, string) error { return errors.New("Xcode is busy") }
	if err := s.giveBack(t.Context(), leave{Name: "watched"}); err == nil || len(s.list()) != 1 {
		t.Fatal(err, s.list())
	}
	s.remove = remove
	if err := s.tidy(t.Context()); err != nil || !slices.Equal(r.names(), []string{"Somebody's own", "new"}) {
		t.Fatal(err, r.names())
	}

	// If iOS cannot say what is there, Androids still go, and no iPhone is forgotten.
	exists := s.exists
	s.exists = func(context.Context) (map[string]bool, error) { return map[string]bool{}, errors.New("no answer") }
	if err := s.tidy(t.Context()); err == nil || len(s.list()) != 1 {
		t.Fatal(err, s.list())
	}
	s.exists = exists

	// An agent takes neither one of another thread nor one that somebody watches, and a failed ask only what it made.
	mine, ask := Thread{ID: "mine"}, time.Now()
	h, err := s.make(t.Context(), Ask{Name: "shown", Hours: 1, Thread: mine, Since: ask})
	if err != nil {
		t.Fatal(err)
	}
	watched = h.ID
	for want, l := range map[string]leave{
		"simulator_taken":   {Name: "shown", Thread: Thread{ID: "another"}},
		"simulator_watched": {Name: h.ID, Thread: mine},
		"":                  {Name: "shown", Since: ask.Add(time.Second)},
	} {
		err := s.giveBack(t.Context(), l)
		var p *node.Problem
		if errors.As(err, &p); (p == nil) != (want == "") || p != nil && p.Code != want || len(s.list()) != 2 {
			t.Fatal(want, err, s.list())
		}
	}
	watched = ""
	if err := s.giveBack(t.Context(), leave{Name: "shown", Thread: mine}); err != nil || len(s.list()) != 1 {
		t.Fatal(err, s.list())
	}
	// Programs up to v0.5.3 send only the name.
	var old leave
	if err := json.Unmarshal([]byte(`"new"`), &old); err != nil || old.Name != "new" || !old.Force {
		t.Fatal(old, err)
	}

	// It goes soon after its thread is finished. One that somebody wanted after that stays, and one that somebody kept.
	for _, thread := range []string{"works", "just finished", "finished", "wanted", "kept"} {
		if _, err := s.make(t.Context(), Ask{Name: thread, Hours: 1, Thread: Thread{ID: thread}}); err != nil {
			t.Fatal(err)
		}
	}
	ago := func(d time.Duration) time.Time { return time.Now().Add(-d) }
	over["just finished"], over["finished"], over["wanted"], over["kept"] = ago(grace-time.Minute), ago(grace+time.Minute), ago(time.Hour), ago(time.Hour)
	if err := s.change(func(all []Held) []Held {
		for i, h := range all {
			if h.Name != "wanted" {
				all[i].Asked = ago(2 * time.Hour)
			}
			all[i].Kept = h.Name == "kept"
		}
		return all
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.tidy(t.Context()); err != nil || !slices.Equal(r.names(), []string{"Somebody's own", "just finished", "kept", "new", "wanted", "works"}) {
		t.Fatal(err, r.names())
	}
}

func TestPick(t *testing.T) {
	systems := map[string][]string{"9.3": {"iPhone 6"}, "26.5": {"iPhone 17 Pro", "iPad mini"}, "27.3": {"iPhone 18 Pro", "iPhone 18"}, "Android 16": {"Pixel 10"}, "Android 17.2": {"Pixel 10", "Pixel Tablet"}}
	for _, x := range []struct{ device, system, want string }{
		{"", "", "27.3 iPhone 18 Pro"}, {"", "26", "26.5 iPhone 17 Pro"}, {"ipad", "", "26.5 iPad mini"}, {"iPhone 18", "", "27.3 iPhone 18"},
		{"", "Android", "Android 17.2 Pixel 10"}, {"pixel", "Android 16", "Android 16 Pixel 10"}, {"pixel tablet", "Android", "Android 17.2 Pixel Tablet"}, {"pixel", "", "has no pixel"},
		{"iPhone 17", "", "has no iPhone 17"}, {"iPhone", "2", "has no iPhone with iOS 2"},
	} {
		v, d, err := pick(systems, x.device, x.system)
		if got := v + " " + d; err == nil && got != x.want || err != nil && err.Error() != x.want {
			t.Error(x, got, err)
		}
	}
}
