package simulator

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"math"
	"math/bits"
	"os"
	"testing"
	"time"

	"github.com/klauspost/reedsolomon"
)

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestVectors(t *testing.T) {
	var v struct {
		Picture, Video         string
		ChunkSize              int
		Chunks, Parity         []string
		Input, State, Feedback struct{ Bytes string }
	}
	raw, err := os.ReadFile("testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	h := make([]byte, header)
	h[0], h[1] = 1, 1
	be.PutUint16(h[2:], 3)
	be.PutUint32(h[4:], 70001)
	be.PutUint32(h[8:], 70001)
	be.PutUint32(h[12:], 4000000001)
	be.PutUint32(h[16:], 812)
	be.PutUint32(h[20:], 2503)
	data := unhex(t, v.Picture)
	p := split(append(h, data...), header+v.ChunkSize, 30)
	if p == nil || p.k != 3 || len(p.chunks) != 5 || !bytes.Equal(p.chunks[1], unhex(t, v.Video)) {
		t.Fatal("VIDEO")
	}
	for i, want := range append(v.Chunks, v.Parity...) {
		if !bytes.Equal(p.chunks[i][header:], unhex(t, want)) || (p.chunks[i][1]&parity != 0) != (i >= p.k) {
			t.Fatalf("row %d", i)
		}
	}
	verifyPatterns(t, p, data)
	remote, points := readInput(unhex(t, v.Input.Bytes))
	if remote != 1016700 || len(points) != 3 {
		t.Fatal("INPUT")
	}
	for i, s := range points {
		if s.seq != 812+uint32(i) || s.gesture != 9 || s.age != []uint32{16700, 8400, 0}[i] || s.phase != []byte{begin, move, move}[i] || math.Abs(float64(s.x)-[]float64{.42, .42, .421}[i]) > 1e-5 || math.Abs(float64(s.y)-[]float64{.7, .69, .6812}[i]) > 1e-5 {
			t.Fatalf("sample %d", i)
		}
		if o := s.other; (o != nil) != (i == 2) || o != nil && (math.Abs(float64(o[0])-.6) > 1e-5 || math.Abs(float64(o[1])-.31) > 1e-5) {
			t.Fatal("second finger", o)
		}
	}
	var clock clocks
	clock.observe(remote, 4000001360)
	if !bytes.Equal(clock.state(814, &picture{epoch: 3, frame: 70000}, 4000002000), unhex(t, v.State.Bytes)) {
		t.Fatal("STATE")
	}
	f, ok := readFeedback(unhex(t, v.Feedback.Bytes))
	if !ok || !f.key || f.epoch != 3 || f.complete != 70001 || f.decoded != 69999 || f.clock != 1016700 || f.trend != -12 || f.loss != 4 || len(f.missing) != 5 || be.Uint32(f.missing) != 70000 || f.missing[4] != 2 {
		t.Fatal("FEEDBACK")
	}
}

func verifyPatterns(t *testing.T, p *picture, data []byte) {
	t.Helper()
	n := len(p.chunks)
	decoder, err := reedsolomon.New(p.k, n-p.k, reedsolomon.WithCauchyMatrix())
	if err != nil {
		t.Fatal(err)
	}
	for mask := 0; mask < 1<<n; mask++ {
		if bits.OnesCount(uint(mask)) > n-p.k {
			continue
		}
		chunks := make([][]byte, n)
		for i, b := range p.chunks {
			if mask&(1<<i) == 0 {
				chunks[i] = b[header:]
			}
		}
		if err := decoder.ReconstructData(chunks); err != nil || !bytes.Equal(bytes.Join(chunks[:p.k], nil)[:len(data)], data) {
			t.Fatalf("unrecoverable mask %b", mask)
		}
	}
}

func frame(size int) []byte {
	b := make([]byte, header+size)
	b[0] = video
	be.PutUint32(b[20:], uint32(size))
	for i := range size {
		b[header+i] = byte(i * 19)
	}
	return b
}

func TestHistoryAndParity(t *testing.T) {
	b := frame(12000)
	p := split(b, packet, 0)
	verifyPatterns(t, p, b[header:])
	if len(split(b, packet, 8).chunks) <= len(p.chunks) {
		t.Fatal("loss did not raise parity")
	}
	if split(frame(255*(packet-header)+1), packet, 0) != nil {
		t.Fatal("unrepresentable k")
	}
	var h history
	for i := range uint32(41) {
		be.PutUint32(b[4:], i-20)
		h.remember(split(b, packet, 0))
	}
	if h.repair(0, ^uint32(19), 1) != nil || h.repair(1, 20, 1) != nil {
		t.Fatal("eviction or epoch mismatch")
	}
	for i := uint32(1); i <= 40; i++ {
		rows := h.repair(0, i-20, 255)
		if len(rows) != p.k {
			t.Fatal("missing repair")
		}
		for j, row := range rows {
			if row[24] != byte(j) || row[26] != byte(len(p.chunks)) || be.Uint32(row[4:]) != i-20 {
				t.Fatal("inconsistent repair header")
			}
		}
		extended := *p
		extended.chunks = append([][]byte(nil), p.chunks...)
		for _, need := range []int{1, 2} {
			extra := h.repair(0, i-20, need)
			if len(extra) != need {
				t.Fatal("wrong repair count")
			}
			for _, row := range extra {
				if int(row[24]) != len(extended.chunks) || row[1]&parity == 0 {
					t.Fatal("duplicate row")
				}
				extended.chunks = append(extended.chunks, row)
			}
		}
		if i == 1 {
			verifyPatterns(t, &extended, b[header:])
		}
	}
}

func BenchmarkParity12KB(b *testing.B) {
	msg := frame(12000)
	for b.Loop() {
		if split(msg, packet, 0) == nil {
			b.Fatal("split")
		}
	}
}

func TestTrend(t *testing.T) {
	r := rateControl{bitrate: 6000000}
	now := time.Now()
	for i, want := range []int{0, 0, 4800000, 0, 0, 0, 0, 3840000} {
		if r.update(report{trend: int16(251 + i)}, now.Add(time.Duration(i)*50*time.Millisecond)) != want {
			t.Fatal(i)
		}
	}
	if r.update(report{trend: 290}, now.Add(351*time.Millisecond)) != 0 || r.rising != 0 {
		t.Fatal("repair burst counted twice")
	}
	now = now.Add(time.Second)
	for i := range 20 {
		if r.update(report{trend: 250, loss: 20}, now.Add(time.Duration(i)*50*time.Millisecond)) != 0 {
			t.Fatal("loss or jitter alone")
		}
	}
	if r.update(report{}, now.Add(time.Second)) != 4224000 {
		t.Fatal("clean second")
	}
}
