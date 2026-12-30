package simulator

import (
	"encoding/binary"
	"sync"
	"time"

	"github.com/klauspost/reedsolomon"
)

var (
	be      = binary.BigEndian
	rsMu    sync.Mutex
	rsCache = map[[2]int]reedsolomon.Encoder{}
)

func rsEncoder(data, par int) (reedsolomon.Encoder, error) {
	key := [2]int{data, par}
	rsMu.Lock()
	enc := rsCache[key]
	rsMu.Unlock()
	if enc != nil {
		return enc, nil
	}
	enc, err := reedsolomon.New(data, par, reedsolomon.WithCauchyMatrix(), reedsolomon.WithMaxGoroutines(1))
	if err != nil {
		return nil, err
	}
	rsMu.Lock()
	if len(rsCache) > 200 { // some 30 KB each
		clear(rsCache)
	}
	rsCache[key] = enc
	rsMu.Unlock()
	return enc, nil
}

const (
	video    = 1
	input    = 2
	state    = 3
	feedback = 4
	pad      = 5
	header   = 27
	key      = 1
	parity   = 2
)

type picture struct {
	epoch  uint16
	frame  uint32
	k      int
	chunks [][]byte
}

func split(msg []byte, limit, loss int) *picture {
	if len(msg) <= header || int(be.Uint32(msg[20:])) != len(msg)-header || limit <= header {
		return nil
	}
	data := msg[header:]
	k := (len(data) + limit - header - 1) / (limit - header)
	if k > 255 {
		return nil
	}
	size := (len(data) + k - 1) / k
	p := &picture{epoch: be.Uint16(msg[2:]), frame: be.Uint32(msg[4:]), k: k}
	n := min(255, k+max(1, (k*(15+min(30, 2*loss))+99)/100))
	p.chunks = make([][]byte, n)
	shards := make([][]byte, n)
	stride := header + size
	slab := make([]byte, n*stride)
	for i := range n {
		b := slab[i*stride : (i+1)*stride : (i+1)*stride]
		copy(b, msg[:header])
		b[24], b[25], b[26] = byte(i), byte(k), byte(n)
		if i < k {
			copy(b[header:], data[min(i*size, len(data)):])
		} else {
			b[1] |= parity
		}
		p.chunks[i] = b
		shards[i] = b[header:]
	}
	if n > k {
		enc, err := rsEncoder(k, n-k)
		if err != nil || enc.Encode(shards) != nil {
			return nil
		}
	}
	return p
}

type history struct {
	ring [40]*picture
	next int
}

func (h *history) remember(p *picture) {
	h.ring[h.next] = p
	h.next = (h.next + 1) % len(h.ring)
}

func (h *history) repair(epoch uint16, frame uint32, need int) [][]byte {
	if need == 0 {
		return nil
	}
	for _, p := range h.ring {
		if p != nil && p.frame == frame && p.epoch == epoch {
			// 255 asks for a whole picture. When the one-byte row space
			// runs out, the systematic rows also cover any remaining gap.
			start := len(p.chunks)
			n := start + need
			if need >= p.k || n > 255 {
				return p.chunks[:p.k]
			}
			enc, err := rsEncoder(p.k, n-p.k)
			if err != nil {
				return nil
			}
			shards := make([][]byte, n)
			for i, b := range p.chunks {
				shards[i] = b[header:]
			}
			extra := make([][]byte, need)
			for i := range extra {
				b := make([]byte, len(p.chunks[0]))
				copy(b, p.chunks[0][:header])
				b[1] |= parity
				b[24], b[26] = byte(start+i), byte(n)
				extra[i] = b
				shards[start+i] = b[header:header]
			}
			// Reconstruct fills only the empty output rows. Already-sent rows
			// can still be in flight on the emulated link and remain immutable.
			if enc.Reconstruct(shards) != nil {
				return nil
			}
			p.chunks = append(p.chunks, extra...)
			return extra
		}
	}
	return nil
}

type report struct {
	key                      bool
	epoch                    uint16
	complete, decoded, clock uint32
	trend                    int16
	loss                     int
	missing                  []byte
}

func readFeedback(p []byte) (report, bool) {
	if len(p) < 20 || p[0] != feedback || p[19] > 16 || len(p) != 20+5*int(p[19]) {
		return report{}, false
	}
	return report{p[1]&key != 0, be.Uint16(p[2:]), be.Uint32(p[4:]), be.Uint32(p[8:]), be.Uint32(p[12:]), int16(be.Uint16(p[16:])), int(p[18]), p[20:]}, true
}

type rateControl struct {
	bitrate, loss, rising   int
	clean, lastCut, sampled time.Time
}

func (r *rateControl) update(f report, now time.Time) int {
	r.loss = f.loss
	// A burst of repair requests can repeat one sample many times.
	if now.Sub(r.sampled) < 50*time.Millisecond {
		return 0
	}
	old := r.bitrate
	rising := f.trend > 250 // 25 ms of pictures wait somewhere on the way
	r.sampled = now
	if rising {
		r.clean = time.Time{}
		r.rising++
		if r.rising >= 3 && now.Sub(r.lastCut) >= 250*time.Millisecond {
			r.bitrate = max(2000000, old*80/100)
			r.rising = 0
			r.lastCut = now
		}
	} else {
		r.rising = 0
		if r.clean.IsZero() {
			r.clean = now
		}
		if now.Sub(r.clean) >= time.Second && old < 6000000 {
			r.bitrate = min(6000000, old*110/100)
			r.clean = now
		}
	}
	if old != r.bitrate {
		return r.bitrate
	}
	return 0
}
