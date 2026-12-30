package simulator

import (
	"math"
	"slices"
	"testing"
	"time"
)

func point(seq uint32, g uint16, phase byte) sample {
	return sample{seq: seq, gesture: g, phase: phase, x: .4, y: .6}
}

func TestTouch(t *testing.T) {
	now := time.Now()
	var sent []uint32
	var phases []byte
	f := touch{emit: func(p []byte) {
		if len(p) != 26 || p[0] != input || math.Float32frombits(be.Uint32(p[6:])) != .4 || math.Float32frombits(be.Uint32(p[10:])) != .6 {
			t.Fatal("bad pipe sample")
		}
		sent = append(sent, be.Uint32(p[2:]))
		phases = append(phases, p[1])
	}}
	accept := func(s ...sample) { f.accept(s, 0, 0, now) }
	wait := func(ms int) { now = now.Add(time.Duration(ms) * time.Millisecond); f.expire(now) }
	check := func(want ...uint32) {
		t.Helper()
		if !slices.Equal(want, sent) {
			t.Fatalf("got %v want %v", sent, want)
		}
	}
	accept(point(2, 1, move))
	wait(20)
	check()
	accept(point(1, 1, begin))
	check(1, 2)
	accept(point(1, 1, begin), point(2, 1, move), point(4, 1, move))
	wait(7)
	check(1, 2)
	accept(point(3, 1, move))
	check(1, 2, 3, 4)
	accept(point(6, 1, move))
	wait(8)
	accept(point(5, 1, move))
	check(1, 2, 3, 4, 6)
	accept(point(8, 2, begin))
	wait(9)
	check(1, 2, 3, 4, 6)
	accept(point(7, 1, end))
	check(1, 2, 3, 4, 6, 7, 8)
	wait(499)
	if !f.down {
		t.Fatal("early lift")
	}
	wait(1)
	f.lift()
	accept(point(9, 2, move), point(10, 2, end))
	check(1, 2, 3, 4, 6, 7, 8, 8)
	if !slices.Equal(phases, []byte{begin, move, move, move, move, end, begin, end}) || f.down || f.received != 10 {
		t.Fatal("safety lift")
	}
}

func TestLateAndEdges(t *testing.T) {
	for _, tc := range []struct {
		x, y       float32
		age, delay uint32
		ok         bool
	}{
		{.5, .5, 399000, 1000, true}, {.5, .5, 399001, 1000, false}, {.5, .5, 400001, 0, false},
		{.015, .064, 0, 0, true}, {.985, .953, 0, 0, true},
		{.014, .5, 0, 0, false}, {.986, .5, 0, 0, false}, {.5, .063, 0, 0, false}, {.5, .954, 0, 0, false},
	} {
		n := 0
		f := touch{emit: func([]byte) { n++ }}
		s := point(1, 1, begin)
		s.x, s.y, s.age = tc.x, tc.y, tc.age
		m := point(2, 1, move)
		m.x, m.y = 0, 1
		f.accept([]sample{s, m, point(3, 1, end)}, tc.delay, 0, time.Now())
		if (tc.ok && n != 3) || (!tc.ok && n != 0) || f.received != 3 || f.down {
			t.Fatal("unexpected gesture acceptance")
		}
		f.accept([]sample{point(4, 2, begin)}, 0, 0, time.Now())
		if !f.down {
			t.Fatal("next gesture lost")
		}
	}
}

func TestClockAndSequenceWrap(t *testing.T) {
	var c clocks
	c.observe(0xfffffff0, 0)
	if c.observe(1, 17) != 0 || c.observe(0xfff00000, 100) < 400000 || c.echo != 1 || c.arrival != 17 {
		t.Fatal("clock wrap or stale echo")
	}
	f := touch{received: 0xfffffffd, emit: func([]byte) {}}
	f.accept([]sample{point(0xfffffffe, 1, begin), point(0, 1, move), point(1, 1, end)}, 0, 0, time.Time{})
	f.expire(time.Time{}.Add(8 * time.Millisecond))
	if f.last.seq != 1 || f.down {
		t.Fatal("sequence wrap")
	}
}
