package simulator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os/exec"
	"strings"
	"time"
)

// stream is what shows a simulator: pictures come out, touches and wishes go in, in the messages of pipe.go. On a Mac
// it is the engine, a program. For Android it runs in here and talks to the server of scrcpy.
type stream struct {
	in   io.WriteCloser
	out  io.Reader
	stop func() error // closes in and waits
}

func run(cmd *exec.Cmd) (*stream, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var said bytes.Buffer
	cmd.Stderr = &said
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &stream{in, out, func() error {
		if err := finish(cmd, in); err != nil {
			return errors.Join(err, errors.New(strings.TrimSpace(said.String())))
		}
		return nil
	}}, nil
}

// scrcpy takes the size and the bitrate only when it starts. So there are two, and a restart takes under a second.
type quality struct{ size, bitrate int }

var sharp, plain = quality{1740, 6000000}, quality{1152, 2000000}

const (
	largest = 255 * (packet - header) // bytes of a picture, see split
	calm    = 15 * time.Second        // before it tries the sharp one again, twice as long each time
)

// talk is one run of scrcpy's server.
type talk struct {
	video   io.Reader
	control io.Writer
	close   func()
}

type android struct {
	dial func(context.Context, quality) (*talk, error)
	out  io.Writer

	now     quality
	since   time.Time // it has this quality
	wait    time.Duration
	bitrate int // what the network takes, as show says

	epoch         uint16
	frame, last   uint32 // the last picture and the last touch
	width, height int
	finger        [2]float32
	other         *[2]float32
	down          bool
}

func newAndroid(dial func(context.Context, quality) (*talk, error)) *stream {
	ctx, cancel := context.WithCancel(context.Background())
	inside, in := io.Pipe()
	out, outside := io.Pipe()
	a := &android{dial: dial, out: outside, now: sharp, wait: calm, bitrate: sharp.bitrate}
	messages := make(chan []byte, 256) // more than show sends at once, as both could wait for the other
	go func() {
		defer close(messages)
		for {
			p, err := readMessage(inside)
			if err != nil {
				return
			}
			select {
			case messages <- p:
			case <-ctx.Done():
				return
			}
		}
	}()
	over := make(chan error, 1)
	go func() {
		err := a.run(ctx, messages)
		outside.Close()
		inside.Close()
		over <- err
	}()
	return &stream{in, out, func() error {
		in.Close()
		cancel()
		out.Close()
		return <-over
	}}
}

func (a *android) run(ctx context.Context, messages <-chan []byte) error {
	for again := true; again; {
		type answer struct {
			t   *talk
			err error
		}
		ready := make(chan answer, 1)
		go func(q quality) {
			t, err := a.dial(ctx, q)
			ready <- answer{t, err}
		}(a.now)
		var t *talk
		for t == nil {
			select {
			case r := <-ready:
				if messages != nil && r.err != nil {
					return r.err
				}
				if t = r.t; t == nil {
					return nil
				}
			case p, ok := <-messages: // nobody sees yet what they touch
				if !ok {
					messages = nil // the page left. What starts is stopped below
					continue
				}
				a.hear(p)
			}
		}
		if messages == nil {
			t.close()
			return nil
		}
		a.since = time.Now()
		var err error
		again, err = a.watch(ctx, t, messages)
		a.lift(t)
		t.close()
		if err != nil {
			return err
		}
	}
	return nil
}

// hear reads what the page wishes and keeps what its network takes.
func (a *android) hear(p []byte) (w wish) {
	if len(p) > 0 && p[0] == 6 && json.Unmarshal(p[1:], &w) == nil && w.Bitrate != 0 {
		a.bitrate = w.Bitrate
	}
	return w
}

// part is a message of scrcpy: a picture, the settings of the codec, or the size of what follows.
type part struct {
	flags uint64
	size  uint32
	data  []byte
	at    uint32
}

const (
	starts = 1 << 63
	codecs = 1 << 62
	keyed  = 1 << 61
)

func parts(r io.Reader, out chan<- part, over <-chan struct{}) {
	defer close(out)
	var head [12]byte
	if _, err := io.ReadFull(r, head[:4]); err != nil { // the name of the codec
		return
	}
	for {
		if _, err := io.ReadFull(r, head[:]); err != nil {
			return
		}
		p := part{flags: be.Uint64(head[:]), size: be.Uint32(head[8:])}
		if p.flags&starts == 0 {
			if p.size > 16<<20 {
				return
			}
			p.data = make([]byte, p.size)
			if _, err := io.ReadFull(r, p.data); err != nil {
				return
			}
		}
		p.at = micros()
		select {
		case out <- p:
		case <-over:
			return
		}
	}
}

// watch translates until the page leaves, or until it takes another quality.
func (a *android) watch(ctx context.Context, t *talk, messages <-chan []byte) (again bool, err error) {
	over := make(chan struct{})
	defer close(over)
	incoming := make(chan part)
	go parts(t.video, incoming, over)
	var codec []byte
	var shift uint32 // from Android's clock to this one
	fresh, begun, timed := true, false, false
	asked := time.Now() // the first picture is a key
	coming := true
	// Each one starts the encoder anew. A page that misses something asks every few milliseconds.
	anew := func() {
		if since := time.Since(asked); since > 500*time.Millisecond && (!coming || since > 2*time.Second) {
			asked, coming = time.Now(), true
			_, _ = t.control.Write([]byte{17})
		}
	}
	for {
		select {
		case <-ctx.Done():
			return false, nil
		case p, ok := <-messages:
			if !ok {
				return false, nil
			}
			switch p[0] {
			case input:
				a.touch(t, p)
			case 6:
				w := a.hear(p)
				if w.Key {
					anew()
				}
				a.press(t, w.Pose)
			}
			if a.now == sharp && a.bitrate <= sharp.bitrate/2 {
				a.now = plain
				return true, nil
			}
		case p, ok := <-incoming:
			if !ok {
				return false, errors.New("the server of scrcpy stopped")
			}
			switch {
			case p.flags&starts != 0:
				width, height := int(uint32(p.flags)), int(p.size)
				if fresh || width != a.width || height != a.height {
					a.lift(t)
					a.width, a.height = width, height
					a.epoch++
					begun = false
				}
				fresh = false
				continue
			case p.flags&codecs != 0:
				codec = p.data
				continue
			}
			isKey := p.flags&keyed != 0
			if !isKey && !begun {
				anew()
				continue
			}
			if isKey {
				p.data = append(bytes.Clone(codec), p.data...)
				coming = false
			}
			if len(p.data) > largest {
				if a.now == sharp {
					a.now = plain
					return true, nil
				}
				begun = false // and the page never hears of it
				anew()
				continue
			}
			// The quickest picture tells how far apart the clocks are. They drift a little, so that grows slowly.
			made := uint32(p.flags &^ keyed)
			if late := p.at - made; !timed || int32(late-shift) < 0 {
				shift, timed = late, true
			} else {
				shift++
			}
			if err := a.send(p.data, isKey, made+shift); err != nil {
				return false, nil // the page left
			}
			begun = true
			if a.now == plain && a.bitrate >= sharp.bitrate && time.Since(a.since) > a.wait {
				a.now, a.wait = sharp, 2*a.wait
				return true, nil
			}
		}
	}
}

func (a *android) send(data []byte, isKey bool, made uint32) error {
	base := a.frame
	a.frame++
	p := make([]byte, header, header+len(data))
	p[0] = video
	if isKey {
		p[1], base = key, a.frame
	}
	be.PutUint16(p[2:], a.epoch)
	be.PutUint32(p[4:], a.frame)
	be.PutUint32(p[8:], base)
	be.PutUint32(p[12:], made)
	be.PutUint32(p[16:], a.last)
	be.PutUint32(p[20:], uint32(len(data)))
	return writeMessage(a.out, append(p, data...))
}

// What a finger does, in the numbers of Android.
const (
	lands  = 0
	leaves = 1
	moves  = 2
)

func (a *android) point(t *talk, action byte, finger int, at [2]float32) {
	if a.width == 0 {
		return
	}
	p := make([]byte, 32)
	p[0], p[1] = 2, action
	be.PutUint64(p[2:], uint64(finger))
	be.PutUint32(p[10:], uint32(min(at[0]*float32(a.width), float32(a.width-1))))
	be.PutUint32(p[14:], uint32(min(at[1]*float32(a.height), float32(a.height-1))))
	be.PutUint16(p[18:], uint16(a.width)) // scrcpy ignores a touch on a picture of another size
	be.PutUint16(p[20:], uint16(a.height))
	if action != leaves {
		be.PutUint16(p[22:], math.MaxUint16)
	}
	_, _ = t.control.Write(p)
}

func (a *android) touch(t *talk, p []byte) {
	if len(p) != 26 {
		return
	}
	at := func(i int) float32 { return min(1, max(0, math.Float32frombits(be.Uint32(p[i:])))) }
	phase := p[1] &^ second
	a.last = be.Uint32(p[2:])
	if phase == begin && !a.down {
		a.finger, a.down = [2]float32{at(6), at(10)}, true
		a.point(t, lands, 0, a.finger)
	}
	if !a.down {
		return
	}
	a.finger = [2]float32{at(6), at(10)}
	if phase == end {
		a.lift(t)
		return
	}
	if phase == move {
		a.point(t, moves, 0, a.finger)
	}
	switch two := p[1]&second != 0; {
	case two:
		action := byte(moves)
		if a.other == nil {
			action = lands
		}
		a.other = &[2]float32{at(18), at(22)}
		a.point(t, action, 1, *a.other)
	case a.other != nil:
		a.point(t, leaves, 1, *a.other)
		a.other = nil
	}
}

func (a *android) lift(t *talk) {
	if a.other != nil {
		a.point(t, leaves, 1, *a.other)
	}
	if a.down {
		a.point(t, leaves, 0, a.finger)
	}
	a.down, a.other = false, nil
}

func (a *android) press(t *talk, pose string) {
	code := map[string]byte{"home": 3, "back": 4}[pose]
	if pose == "turn" {
		_, _ = t.control.Write([]byte{11})
	}
	if code != 0 {
		p := make([]byte, 28) // down, then up
		p[5], p[15], p[19] = code, 1, code
		_, _ = t.control.Write(p)
	}
}
