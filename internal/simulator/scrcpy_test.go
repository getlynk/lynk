package simulator

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"
)

// handset plays scrcpy's server: the test writes its pictures and reads the touches.
type handset struct {
	pictures *io.PipeWriter
	touches  chan []byte
	quality  quality
}

func (p handset) Write(b []byte) (int, error) { p.touches <- bytes.Clone(b); return len(b), nil }

func (p handset) say(flags uint64, size int, data []byte) {
	head := be.AppendUint32(be.AppendUint64(nil, flags), uint32(size))
	_, _ = p.pictures.Write(append(head, data...))
}

func TestAndroidStream(t *testing.T) {
	phones := make(chan handset, 1)
	s := newAndroid(func(_ context.Context, q quality) (*talk, error) {
		r, w := io.Pipe()
		p := handset{w, make(chan []byte, 9), q}
		phones <- p
		return &talk{r, p, func() { r.Close() }}, nil
	})
	picture := func(isKey bool, epoch uint16, want string) {
		t.Helper()
		p, err := readMessage(s.out)
		if err != nil || (p[1] == key) != isKey || be.Uint16(p[2:]) != epoch || string(p[header:]) != want {
			t.Fatalf("%v %q", err, p)
		}
	}
	touched := func(p handset, action byte, x, y uint32) {
		t.Helper()
		select {
		case b := <-p.touches:
			if b[0] != 2 || b[1] != action || be.Uint32(b[10:]) != x || be.Uint32(b[14:]) != y || be.Uint16(b[18:]) != 100 || be.Uint16(b[20:]) != 200 {
				t.Fatal(b)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no touch arrived")
		}
	}

	p := <-phones
	_, _ = p.pictures.Write([]byte("h264"))
	p.say(starts|100, 200, nil)
	p.say(codecs, 6, []byte("codec "))
	p.say(5, 4, []byte("late")) // needs a picture that never came
	p.say(keyed|10, 3, []byte("key"))
	p.say(20, 4, []byte("next"))
	picture(true, 1, "codec key")
	picture(false, 1, "next")

	at := func(phase byte, x, y float32) { _ = writeMessage(s.in, sample{phase: phase, x: x, y: y}.message()) }
	at(begin, .5, .5)
	at(move, 1, 0)
	touched(p, lands, 50, 100)
	touched(p, moves, 99, 0)

	// A page that lost something asks again and again. One new picture is on its way already, or was just made.
	for range 9 {
		_ = writeMessage(s.in, []byte("\x06{\"key\":true}"))
	}
	// One too large to send: it starts anew with smaller ones, and the finger does not stay down.
	go p.say(keyed|30, largest, make([]byte, largest))
	touched(p, leaves, 99, 0)
	p = <-phones
	if p.quality != plain {
		t.Fatal(p.quality)
	}
	_, _ = p.pictures.Write([]byte("h264"))
	p.say(starts|50, 100, nil)
	p.say(codecs, 6, []byte("codec "))
	p.say(keyed|10, 5, []byte("small"))
	picture(true, 2, "codec small")
	// Even that can be too large. The page never hears of it, so nobody else asks for another one.
	time.Sleep(550 * time.Millisecond)
	go p.say(keyed|40, largest, make([]byte, largest))
	select {
	case b := <-p.touches:
		if len(b) != 1 || b[0] != 17 {
			t.Fatal(b)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no new picture was asked for")
	}
	if err := s.stop(); err != nil {
		t.Fatal(err)
	}
}
