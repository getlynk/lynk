package simulator

import (
	"math"
	"time"
)

const (
	begin = 0
	move  = 1
	end   = 2

	second  = 4  // added to the phase
	sampled = 11 // bytes of one in a packet
)

type sample struct {
	seq     uint32
	gesture uint16
	phase   byte
	x, y    float32
	other   *[2]float32 // where the second finger is, while it is down
	age     uint32      // microseconds before its packet was sent
	time    uint32      // on this Mac's clock
}

func readInput(p []byte) (uint32, []sample) {
	if len(p) < 12+sampled || p[0] != input || p[1] > 32 || len(p) != 12+sampled*int(p[1]) {
		return 0, nil
	}
	seq := be.Uint32(p[4:]) - uint32(p[1]) + 1
	gesture := be.Uint16(p[2:])
	out := make([]sample, p[1])
	for i := range out {
		b := p[12+i*sampled:]
		phase := b[6] &^ second
		if phase > end {
			return 0, nil
		}
		at := func(i int) float32 { return float32(be.Uint16(b[i:])) / 65535 }
		out[i] = sample{seq: seq + uint32(i), gesture: gesture, phase: phase, x: at(2), y: at(4), age: uint32(be.Uint16(b)) * 100}
		if b[6]&second != 0 {
			out[i].other = &[2]float32{at(7), at(9)}
		}
	}
	return be.Uint32(p[8:]), out
}

func (s sample) message() []byte {
	p := make([]byte, 26)
	p[0], p[1] = input, s.phase
	be.PutUint32(p[2:], s.seq)
	be.PutUint32(p[6:], math.Float32bits(s.x))
	be.PutUint32(p[10:], math.Float32bits(s.y))
	be.PutUint32(p[14:], s.time)
	if s.other != nil {
		p[1] |= second
		be.PutUint32(p[18:], math.Float32bits(s.other[0]))
		be.PutUint32(p[22:], math.Float32bits(s.other[1]))
	}
	return p
}

type touch struct {
	emit          func([]byte)
	pending       map[uint32]sample
	received      uint32
	gesture       uint16
	last          sample
	down, discard bool
	edges         bool // touches at the edge count too: Android has its own gestures there
	gap, silence  time.Time
}

func (t *touch) accept(samples []sample, delay, local uint32, now time.Time) {
	if t.pending == nil {
		t.pending = make(map[uint32]sample)
	}
	for _, s := range samples {
		if int32(s.seq-t.received) <= 0 {
			continue
		}
		if _, ok := t.pending[s.seq]; ok {
			continue
		}
		if len(t.pending) >= 64 && s.seq != t.received+1 {
			continue
		}
		s.age += delay
		s.time = local - s.age
		t.pending[s.seq] = s
	}
	t.silence = now.Add(500 * time.Millisecond)
	t.drain(now)
}

func (t *touch) drain(now time.Time) {
	for len(t.pending) > 0 {
		s, ok := t.pending[t.received+1]
		if !ok {
			// Only skip moves within the same gesture. A new gesture
			// has to wait for the previous end, or for the safety lift.
			for _, v := range t.pending {
				if !ok || v.seq-t.received < s.seq-t.received {
					ok = true
					s = v
				}
			}
			if (!t.down && !t.discard) || s.gesture != t.gesture || s.phase == begin {
				t.gap = time.Time{}
				return
			}
			if t.gap.IsZero() {
				t.gap = now.Add(8 * time.Millisecond)
			}
			if now.Before(t.gap) {
				return
			}
		}
		if s.phase == begin {
			if t.down {
				return
			}
			t.gesture = s.gesture
			t.discard = s.age > 400000 || !t.edges && (s.x < .015 || s.x > .985 || s.y < .064 || s.y > .953)
		} else if s.gesture != t.gesture || (!t.down && !t.discard) {
			return
		}
		t.gap = time.Time{}
		delete(t.pending, s.seq)
		t.received = s.seq
		if !t.discard {
			t.down = s.phase != end
			t.last = s
			t.emit(s.message())
		}
		if s.phase == end {
			t.discard = false
		}
	}
}

func (t *touch) lift() {
	if t.down {
		s := t.last
		s.phase = end
		s.time = micros()
		t.emit(s.message())
		t.down = false
	}
}

func (t *touch) expire(now time.Time) {
	if !t.silence.IsZero() && !now.Before(t.silence) {
		t.lift()
		t.silence = time.Time{}
		t.gap = time.Time{}
		clear(t.pending)
		// Consume tardy moves without resurrecting this gesture.
		t.discard = true
	}
	if !t.gap.IsZero() && !now.Before(t.gap) {
		t.drain(now)
	}
}

// Offset is unknown. The smallest observed arrival minus send time
// estimates it plus the irreducible one-way delay. All arithmetic wraps.
type clocks struct {
	echo, arrival, minimum uint32
	known                  bool
}

func (c *clocks) observe(remote, local uint32) uint32 {
	d := local - remote
	if !c.known || int32(d-c.minimum) < 0 {
		c.minimum = d
	}
	if !c.known || int32(remote-c.echo) > 0 {
		c.echo, c.arrival = remote, local
	}
	c.known = true
	return d - c.minimum
}

// state says which touches arrived and which picture is the newest: that one can get lost whole, and no other
// may follow for a long time.
func (c clocks) state(received uint32, newest *picture, now uint32) []byte {
	p := make([]byte, 20)
	p[0] = state
	if newest != nil {
		p[1] = 1
		be.PutUint16(p[2:], newest.epoch)
		be.PutUint32(p[8:], newest.frame)
	}
	be.PutUint32(p[4:], received)
	be.PutUint32(p[12:], c.echo)
	if c.known {
		be.PutUint32(p[16:], now-c.arrival)
	}
	return p
}
