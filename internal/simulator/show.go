package simulator

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/quic-go/webtransport-go"
)

// wish goes to the engine. The page may only choose the size and the codec.
type wish struct {
	Bitrate int    `json:"bitrate,omitempty"`
	Key     bool   `json:"key,omitempty"` // the next picture must not need an earlier one
	Size    int    `json:"maxDimension,omitempty"`
	Codec   string `json:"codec,omitempty"`
}

type message struct {
	bytes []byte
	at    time.Time
}

// show runs the engine for one page until the page leaves, or returns what to tell it.
func (s *service) show(ctx context.Context, x device, engine *exec.Cmd, c *webtransport.Session, lines *bufio.Scanner, over <-chan struct{}) string {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stdin, err := engine.StdinPipe()
	if err != nil {
		return err.Error()
	}
	stdout, err := engine.StdoutPipe()
	if err != nil {
		return err.Error()
	}
	var said bytes.Buffer
	engine.Stderr = &said
	if err := engine.Start(); err != nil {
		return err.Error()
	}
	defer func() {
		cancel()
		err := finish(engine, stdin) // the engine lifts the finger and leaves
		if text := strings.TrimSpace(said.String()); err != nil {
			s.d.Log.Error("simulator", "error", err, "engine", text)
		}
	}()

	pictures := make(chan message)
	go func() {
		defer close(pictures)
		for {
			p, err := readMessage(stdout)
			if err != nil {
				return
			}
			select {
			case pictures <- message{p, time.Now()}:
			case <-ctx.Done():
				_, _ = io.Copy(io.Discard, stdout)
				return
			}
		}
	}()
	wishes := make(chan wish)
	go func() {
		defer cancel()
		s.controls(ctx, x, lines, wishes)
	}()
	incoming := make(chan []byte, 64)
	go func() {
		defer cancel()
		for {
			p, err := c.ReceiveDatagram(ctx)
			if err != nil {
				return
			}
			if len(p) == 0 || len(p) > packet {
				continue
			}
			select {
			case incoming <- p:
			case <-ctx.Done():
				return
			}
		}
	}()

	write := func(p []byte) {
		if writeMessage(stdin, p) != nil {
			cancel()
		}
	}
	finger := touch{emit: write}
	defer finger.lift()
	rate := rateControl{bitrate: 6000000}
	want := func(w wish) {
		p, _ := json.Marshal(w)
		write(append([]byte{6}, p...))
	}
	// Every browser can show H.264. One that can show HEVC asks for it.
	want(wish{Bitrate: rate.bitrate, Key: true, Codec: "h264"})

	var clock clocks
	var sent history
	var newest *picture
	var pending [][]byte
	var first, next time.Time
	start := time.Now()
	lastSend, lastState, lastSeen := start, start, start
	send := func(p []byte) {
		lastSend = time.Now()
		if c.SendDatagram(p) != nil {
			cancel()
		}
	}
	sendState := func() {
		lastState = time.Now()
		send(clock.state(finger.received, newest, micros()))
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		now := time.Now()
		if now.Sub(lastSeen) >= 3*time.Second {
			return ""
		}
		finger.expire(now)
		if now.Sub(lastState) >= 50*time.Millisecond {
			sendState()
		}
		if now.Sub(lastSend) >= 20*time.Millisecond { // keeps the phone's Wi-Fi awake
			send([]byte{pad})
		}
		for len(pending) > 0 && !next.After(time.Now()) {
			send(pending[0])
			pending = pending[1:]
			if len(pending) > 0 {
				// From the first packet on, so that late timers don't add up.
				count := int(pending[0][26])
				span := min(1500*time.Microsecond, time.Duration(count-1)*60*time.Microsecond)
				next = first.Add(span * time.Duration(count-len(pending)) / time.Duration(count-1))
			}
		}
		wake := lastSend.Add(20 * time.Millisecond)
		if len(pending) > 0 {
			wake = next
		}
		for _, d := range []time.Time{lastState.Add(50 * time.Millisecond), finger.gap, finger.silence, lastSeen.Add(3 * time.Second)} {
			if !d.IsZero() && d.Before(wake) {
				wake = d
			}
		}
		timer.Reset(time.Until(wake))
		select {
		case <-ctx.Done():
			return ""
		case <-over:
			return x.Name + " is open on another device."
		case <-timer.C:
		case w := <-wishes:
			lastSeen = time.Now()
			want(w)
		case m, ok := <-pictures:
			if !ok {
				return x.Name + " stopped."
			}
			p := m.bytes
			if p[0] != video {
				continue
			}
			pic := split(p, packet, rate.loss)
			if pic == nil {
				want(wish{Key: true})
				continue
			}
			sent.remember(pic)
			pending, first, next = pic.chunks, m.at, m.at
			started := newest != nil
			newest = pic
			if !started {
				sendState()
			}
		case p := <-incoming:
			lastSeen = time.Now()
			local := micros()
			switch p[0] {
			case input:
				remote, samples := readInput(p)
				if samples != nil {
					delay := clock.observe(remote, local)
					if newest != nil {
						finger.accept(samples, delay, local, lastSeen)
					}
					sendState()
				}
			case feedback:
				f, ok := readFeedback(p)
				if !ok {
					continue
				}
				clock.observe(f.clock, local)
				if b := rate.update(f, lastSeen); b != 0 || f.key {
					want(wish{Bitrate: b, Key: f.key})
				}
				for m := f.missing; len(m) > 0; m = m[5:] {
					for _, chunk := range sent.repair(f.epoch, be.Uint32(m), int(m[4])) {
						send(chunk)
					}
				}
			}
		}
	}
}

// controls reads what the page asks for, one JSON object per line.
func (s *service) controls(ctx context.Context, x device, lines *bufio.Scanner, out chan<- wish) {
	move := s.mover(ctx, x)
	for lines.Scan() {
		var m struct {
			Pose, Codec string
			Size        int
			Key         bool
		}
		if json.Unmarshal(lines.Bytes(), &m) != nil {
			return
		}
		if m.Pose != "" {
			move(m.Pose)
			continue
		}
		w := wish{Key: m.Key}
		if m.Codec == "hevc" {
			w.Codec = m.Codec
		}
		if m.Size != 0 {
			w.Size = min(4096, max(256, m.Size))
		}
		select {
		case out <- w:
		case <-ctx.Done():
			return
		}
	}
}
