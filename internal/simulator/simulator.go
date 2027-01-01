// Package simulator gives iOS and Android simulators to whoever asks, on the machine with the most room (queue.go), and
// shows a running one on the page and takes its touches (listen.go, show.go). iOS runs on a Mac, or on Linux with
// x86Sim. Android runs on Linux with Google's emulator (android_linux.go, scrcpy.go).
package simulator

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/t3"
)

type device struct {
	ID, Name       string
	Folds, Android bool
}

// mac is what only a Mac can do, or x86Sim on Linux. Tests bring their own.
type mac struct {
	find    func(ctx context.Context, name string) (device, error)                  // one that runs, by name or ID
	engine  func(ctx context.Context, id string, args ...string) (*exec.Cmd, error) // the first time it takes a few seconds
	pose    func(ctx context.Context, x device) (*exec.Cmd, error)                  // reads poses, one a line
	create  func(ctx context.Context, name, device, system string) (id string, err error)
	boot    func(ctx context.Context, id string) error // and wait until it can be used
	remove  func(ctx context.Context, id string) error
	exists  func(ctx context.Context) (map[string]bool, error)     // by ID
	systems func(ctx context.Context) (map[string][]string, error) // see Told

	// Only Android has these.
	stream func(ctx context.Context, id string) (*stream, error)
	adb    func(id string) string // the command that reaches it

	// Only x86Sim has these. It shows its simulators itself, so it has no engine and no pose.
	x86sim bool
	full   func(ctx context.Context) bool // runs as many as it may
	still  func(ctx context.Context, x device) ([]byte, error)
	link   func(ctx context.Context, f settings.Files, on string, x device) (string, error)
}

type service struct {
	mac
	d   *node.Daemon
	ctx context.Context

	mu     sync.Mutex
	shown  map[string]*turn // by the simulator's ID
	turned map[string]bool
}

// turn belongs to the page that uses a simulator now. The next one takes over.
type turn struct{ over, done chan struct{} }

func Start(d *node.Daemon) { start(d, local, machine.Choose) }

func start(d *node.Daemon, m mac, choose func([]settings.Machine, map[string]node.Look, machine.Need) (machine.Choice, error)) {
	s := &service{mac: m, d: d, shown: map[string]*turn{}, turned: map[string]bool{}}
	own, err := openShelf(d.Node, m, s.inUse, s.finished)
	if err != nil {
		d.Log.Error("simulators", "error", err)
		return
	}
	ready := make(chan struct{})
	changed := make(chan struct{}, 1)
	own.news = func() { signal(changed) }
	handle := func(path string, f func(ctx context.Context, body *json.Decoder) (any, error)) {
		d.Mux.HandleFunc("POST /simulator/"+path, func(w http.ResponseWriter, r *http.Request) {
			<-ready
			out, err := f(r.Context(), json.NewDecoder(r.Body))
			signal(changed)
			if err != nil {
				node.Reject(w, err, http.StatusBadRequest)
				return
			}
			node.Reply(w, out)
		})
	}
	handle("pass", func(ctx context.Context, body *json.Decoder) (any, error) {
		var name string
		if err := body.Decode(&name); err != nil {
			return nil, err
		}
		if own.isStarting(name) {
			return pass{Starting: true}, nil
		}
		return s.pass(ctx, name)
	})
	handle("finished", func(ctx context.Context, body *json.Decoder) (any, error) {
		var thread string
		if err := body.Decode(&thread); err != nil {
			return nil, err
		}
		return t3.Finished(ctx, d.Node, thread)
	})
	handle("make", func(ctx context.Context, body *json.Decoder) (any, error) {
		var a Ask
		if err := body.Decode(&a); err != nil {
			return nil, err
		}
		return own.make(ctx, a)
	})
	handle("drop", func(ctx context.Context, body *json.Decoder) (any, error) {
		var l leave
		if err := body.Decode(&l); err != nil {
			return nil, err
		}
		return true, own.giveBack(ctx, l)
	})
	handle("keep", func(ctx context.Context, body *json.Decoder) (any, error) {
		var a Ask
		if err := body.Decode(&a); err != nil {
			return nil, err
		}
		return own.keep(a.Name, func(h *Held) { h.Until, h.Kept = time.Now().Add(time.Duration(a.Hours)*time.Hour), true })
	})
	handle("picture", func(ctx context.Context, body *json.Decoder) (any, error) {
		var name string
		if err := body.Decode(&name); err != nil {
			return nil, err
		}
		return s.picture(ctx, name)
	})
	var q *queue
	if d.IsHub() {
		q = &queue{d: d, choose: choose, wake: make(chan struct{}, 1)}
		d.Mux.HandleFunc("POST /simulator/ask", q.serve)
		handle("cancel", func(_ context.Context, body *json.Decoder) (any, error) {
			var a Ask
			if err := body.Decode(&a); err != nil {
				return nil, err
			}
			return q.cancel(a), nil
		})
	}
	d.Go(func(ctx context.Context) {
		s.ctx = ctx
		close(ready)
		var systems map[string][]string
		var looked, cleaned time.Time
		for {
			if m.systems != nil && time.Since(looked) > 10*time.Minute {
				if now, err := m.systems(ctx); err == nil {
					systems, looked = now, time.Now()
				}
			}
			if time.Since(cleaned) > time.Minute {
				if err := own.tidy(ctx); err != nil {
					d.Log.Error("simulators", "error", err)
				}
				cleaned = time.Now()
			}
			t := Told{Held: own.list()}
			for i, h := range t.Held {
				if t.Held[i].Starting = own.isStarting(h.Name); h.ADB != "" && !t.Held[i].Starting {
					_, err := m.find(ctx, h.ID)
					t.Held[i].Off = err != nil
				}
			}
			t.Systems, t.Android = apart(systems)
			t.X86Sim = m.x86sim && len(t.Systems) > 0
			t.Full = t.X86Sim && m.full(ctx)
			pause, wake := time.Minute, changed
			if q != nil {
				q.step(ctx)
				if t.Waiting, wake = q.list(), q.wake; len(t.Waiting) > 0 {
					pause = 5 * time.Second
				}
			}
			_ = d.Tell("simulators", t)
			select {
			case <-ctx.Done():
				return
			case <-changed:
			case <-wake:
			case <-time.After(pause):
			}
		}
	})
}

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

func taken(name string, t Thread, by string) error {
	return node.Fix("simulator_taken", name+" is there for "+cmp.Or(t.Title, by), "lynk simulator rm "+name+" --force", true)
}

func missing(name string) error {
	return node.Fix("simulator_missing", "LYNK holds no simulator called "+name, "lynk simulator list", false)
}

// picture is what a simulator shows now, as JPEG.
func (s *service) picture(ctx context.Context, name string) ([]byte, error) {
	x, err := s.find(ctx, name)
	if err != nil {
		return nil, err
	}
	if s.still != nil {
		return s.still(ctx, x)
	}
	engine, err := s.engine(ctx, x.ID, "still")
	if err != nil {
		return nil, err
	}
	stop := time.AfterFunc(5*time.Second, func() { engine.Process.Kill() })
	defer stop.Stop()
	return engine.Output()
}

// Picture asks the Mac for what a simulator shows now, as JPEG.
func Picture(ctx context.Context, n *node.Node, on, name string) (b []byte, err error) {
	err = n.JSON(ctx, on, "POST", "/simulator/picture", name, &b)
	return b, err
}

func (s *service) inUse(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shown[id] != nil
}

// finished asks the machine of a thread. When that one is away, the simulator just stays until its time is over.
func (s *service) finished(ctx context.Context, t Thread) (at time.Time) {
	ctx, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	if err := s.d.JSON(ctx, t.Machine, "POST", "/simulator/finished", t.ID, &at); err != nil {
		return time.Time{}
	}
	return at
}

func (s *service) begin(id string) *turn {
	t := &turn{make(chan struct{}), make(chan struct{})}
	s.mu.Lock()
	last := s.shown[id]
	s.shown[id] = t
	s.mu.Unlock()
	if last != nil {
		close(last.over)
		<-last.done
	}
	return t
}

func (s *service) end(id string, t *turn) {
	s.mu.Lock()
	if s.shown[id] == t {
		delete(s.shown, id)
	}
	s.mu.Unlock()
	close(t.done)
}

// finish closes the input of a helper, which then leaves by itself.
func finish(cmd *exec.Cmd, in io.Closer) error {
	in.Close()
	kill := time.AfterFunc(2*time.Second, func() { cmd.Process.Kill() })
	defer kill.Stop()
	return cmd.Wait()
}

// mover folds or turns a simulator, or takes it home, until the end of ctx.
func (s *service) mover(ctx context.Context, x device) func(pose string) {
	poses := make(chan string, 8)
	go func() {
		cmd, err := s.pose(ctx, x)
		if err != nil {
			s.d.Log.Error("simulator", "error", err)
			return
		}
		in, err := cmd.StdinPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			s.d.Log.Error("simulator", "error", err)
			return
		}
		defer finish(cmd, in)
		for {
			select {
			case <-ctx.Done():
				return
			case p := <-poses:
				if _, err := fmt.Fprintln(in, p); err != nil {
					s.d.Log.Error("simulator", "pose", p, "error", err)
					return
				}
			}
		}
	}()
	return func(pose string) {
		if pose = s.known(x, pose); pose != "" {
			select {
			case poses <- pose:
			default: // the Mac does not keep up
			}
		}
	}
}

func (s *service) known(x device, pose string) string {
	switch {
	case pose == "turn":
		s.mu.Lock()
		s.turned[x.ID] = !s.turned[x.ID]
		pose = "portrait"
		if s.turned[x.ID] {
			pose = "landscape-left"
		}
		s.mu.Unlock()
	case pose != "home" && (!x.Folds || pose != "open" && pose != "closed"):
		return ""
	}
	return pose
}
