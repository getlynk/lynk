package simulator

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quic-go/webtransport-go"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/site"
	"github.com/getlynk/lynk/internal/testnet"
)

//go:embed testdata/rows.h264
var clip []byte

// The test program is its own engine: real pictures of made-up sizes, 60 a second.
func TestMain(m *testing.M) {
	if os.Getenv("LYNK_TEST_ENGINE") == "" {
		os.Exit(m.Run())
	}
	mark := []byte{0, 0, 0, 1, 9}
	frames := bytes.Split(clip, mark)[1:]
	commands := make(chan []byte)
	go func() {
		defer close(commands)
		for {
			p, err := readMessage(os.Stdin)
			if err != nil {
				return
			}
			commands <- p
		}
	}()
	var frame, last uint32
	index := 0
	for tick := time.NewTicker(time.Second / 60); ; {
		select {
		case p, ok := <-commands:
			if !ok {
				os.Exit(0)
			}
			if p[0] == input {
				last = be.Uint32(p[2:])
			} else if bytes.Contains(p, []byte(`"key":true`)) {
				index = 0
			}
		case <-tick.C:
			frame++
			size := 12500 * (70 + int(frame*37%51)) / 100
			p := make([]byte, header, header+4*size)
			p[0], p[3] = video, 1
			be.PutUint32(p[4:], frame)
			be.PutUint32(p[8:], frame-1)
			if index == 0 {
				size *= 4
				p[1] = key
				be.PutUint32(p[8:], frame)
			}
			be.PutUint32(p[12:], micros())
			be.PutUint32(p[16:], last)
			be.PutUint32(p[20:], uint32(size))
			p = append(append(append(p, mark...), frames[index]...), 0, 0, 0, 1, 12) // the rest is filler
			for len(p) < header+size-1 {
				p = append(p, 255)
			}
			if writeMessage(os.Stdout, append(p, 128)) != nil {
				os.Exit(1)
			}
			index = (index + 1) % len(frames)
		}
	}
}

func network(t *testing.T) *node.Daemon {
	phone := device{ID: "A1", Name: "iPhone 17", Folds: true}
	fake := mac{
		find: func(_ context.Context, name string) (device, error) {
			if name != phone.Name {
				return device{}, node.Fix("server_missing", "no iOS simulator called "+name+" runs here", "lynk server list", false)
			}
			return phone, nil
		},
		engine: func(context.Context, string, ...string) (*exec.Cmd, error) {
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), "LYNK_TEST_ENGINE=1")
			return cmd, nil
		},
		pose: func(context.Context, device) (*exec.Cmd, error) { return exec.Command("cat"), nil },
	}
	return testnet.New(t, "one").Start("one", func(d *node.Daemon) { start(d, fake, nil) })
}

type page struct {
	*webtransport.Session
	lines *bufio.Reader
	say   func(string)
}

func open(t *testing.T, d *node.Daemon, origin string) (page, error) {
	t.Helper()
	var p pass
	if err := d.JSON(t.Context(), "one", "POST", "/simulator/pass", "iPhone 17", &p); err != nil {
		t.Fatal(err)
	}
	return use(t, p, origin, 5*time.Second)
}

func use(t *testing.T, p pass, origin string, patience time.Duration) (page, error) {
	dial := &webtransport.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, // the pinned certificate counts, as in the browser
		VerifyConnection: func(cs tls.ConnectionState) error {
			if sum := sha256.Sum256(cs.PeerCertificates[0].Raw); base64.StdEncoding.EncodeToString(sum[:]) != p.Hash {
				return errors.New("another certificate")
			}
			return nil
		}}}
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	_, c, err := dial.Dial(ctx, p.URL, http.Header{"Origin": {origin}})
	if err != nil {
		return page{}, err
	}
	t.Cleanup(func() { c.CloseWithError(0, ""); dial.Close() })
	stream, err := c.OpenStreamSync(ctx)
	if err != nil {
		return page{}, err
	}
	say := func(s string) { _, _ = stream.Write([]byte(s + "\n")) }
	say(p.Token)
	return page{c, bufio.NewReader(stream), say}, nil
}

func TestPass(t *testing.T) {
	d := network(t)
	origin := site.PageAddress(d.Settings())
	var p pass
	if err := d.JSON(t.Context(), "one", "POST", "/simulator/pass", "iPhone 99", &p); err == nil || !strings.Contains(err.Error(), "no iOS simulator called iPhone 99") {
		t.Fatal(err)
	}
	if _, err := open(t, d, "https://elsewhere.example"); err == nil {
		t.Fatal("another website got in")
	}
	if err := d.JSON(t.Context(), "one", "POST", "/simulator/pass", "iPhone 17", &p); err != nil || !p.Folds {
		t.Fatal(p, err)
	}
	wrong := p
	wrong.Token = "guess"
	if c, err := use(t, wrong, origin, 5*time.Second); err != nil {
		t.Fatal(err)
	} else if _, err := c.ReceiveDatagram(t.Context()); err == nil {
		t.Fatal("a wrong token got in")
	}
	first, err := use(t, p, origin, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.ReceiveDatagram(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := use(t, p, origin, 300*time.Millisecond); err == nil { // nobody listens there any more
		t.Fatal("a pass worked twice")
	}
	// The next device takes over, and the first one hears why.
	second, err := open(t, d, origin)
	if err != nil {
		t.Fatal(err)
	}
	line, err := first.lines.ReadString('\n')
	if err != nil || !strings.Contains(line, "iPhone 17 is open on another device") {
		t.Fatal(line, err)
	}
	watch(t, second, 20*time.Second, 10, true)
}

// lossy drops packets below QUIC and holds back the others for 40 ms.
type lossy struct {
	net.PacketConn
	every, sent atomic.Int64
	queue       chan func()
}

func (p *lossy) WriteTo(b []byte, to net.Addr) (int, error) {
	if len(b) > 900 && p.sent.Add(1)%p.every.Load() == 0 {
		return len(b), nil
	}
	b, at := bytes.Clone(b), time.Now().Add(40*time.Millisecond)
	p.queue <- func() { time.Sleep(time.Until(at)); _, _ = p.PacketConn.WriteTo(b, to) }
	return len(b), nil
}

func TestLoss(t *testing.T) {
	if testing.Short() {
		t.Skip("watches for five seconds")
	}
	t.Cleanup(func() { socket = net.ListenPacket })
	socket = func(network, address string) (net.PacketConn, error) {
		c, err := net.ListenPacket(network, address)
		p := &lossy{PacketConn: c, queue: make(chan func(), 1024)}
		p.every.Store(50)
		go func() {
			for send := range p.queue {
				send()
			}
		}()
		return p, err
	}
	d := network(t)
	c, err := open(t, d, site.PageAddress(d.Settings()))
	if err != nil {
		t.Fatal(err)
	}
	// Without window, one packet lost in fifty makes pictures over half a second old.
	if got := watch(t, c, 5*time.Second, 0, false); got.pictures < 250 || got.age > 60*time.Millisecond {
		t.Fatalf("%d pictures, 95%% are at most %s old", got.pictures, got.age)
	}
}

type seen struct {
	pictures int
	age      time.Duration // of 95 in 100, when enough of it was there
}

// watch is a page that touches once, and asks again for what it missed if it repairs. It leaves when its touch
// was in a picture and it has enough of them, or after that time.
func watch(t *testing.T, c page, long time.Duration, enough int, repair bool) seen {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), long)
	defer cancel()
	touch := []byte{input, 1, 0, 1, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 128, 0, 128, 0, begin, 0, 0, 0, 0}
	type frame struct {
		have  [255]bool
		n, k  int
		asked time.Time
	}
	frames := map[uint32]*frame{}
	var newest uint32
	var ages []uint32
	var taken, visible bool
	said := time.Now().Add(-time.Second)
	for enough == 0 || !visible || len(ages) < enough {
		if time.Since(said) > 20*time.Millisecond {
			said = time.Now()
			if taken {
				_ = c.SendDatagram([]byte{pad})
			} else {
				be.PutUint32(touch[8:], micros()) // an old touch is dropped
				_ = c.SendDatagram(touch)
			}
		}
		b, err := c.ReceiveDatagram(ctx)
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if b[0] == state && be.Uint32(b[4:]) == 1 {
			taken = true
		}
		if b[0] != video {
			continue
		}
		visible = visible || be.Uint32(b[16:]) == 1
		id := be.Uint32(b[4:])
		if newest == 0 {
			newest = id - 1
		}
		for ; newest < id; newest++ {
			frames[newest+1] = &frame{}
		}
		f := frames[id]
		if f == nil || f.have[b[24]] {
			continue
		}
		f.have[b[24]] = true
		f.n++
		if f.k = int(b[25]); f.n == f.k {
			ages = append(ages, micros()-be.Uint32(b[12:]))
		}
		if !repair {
			continue
		}
		ask := make([]byte, 20)
		ask[0] = feedback
		copy(ask[2:4], b[2:4])
		be.PutUint32(ask[12:], micros())
		for i, old := range frames {
			if i < newest && ask[19] < 16 && (old.k == 0 || old.n < old.k) && time.Since(old.asked) > 100*time.Millisecond {
				old.asked = time.Now()
				need := 255
				if old.k > 0 {
					need = old.k - old.n
				}
				ask = append(be.AppendUint32(ask, i), byte(need))
				ask[19]++
			}
		}
		if ask[19] > 0 {
			_ = c.SendDatagram(ask)
		}
	}
	if !visible || len(ages) < enough {
		t.Fatalf("the touch arrived: %v, a picture shows it: %v, %d pictures", taken, visible, len(ages))
	}
	slices.Sort(ages)
	if len(ages) == 0 {
		return seen{}
	}
	return seen{len(ages), time.Duration(ages[len(ages)*95/100]) * time.Microsecond}
}

type said struct { // the buffer has a name, or its ReadFrom would go around the lock
	sync.Mutex
	text bytes.Buffer
}

func (s *said) Write(p []byte) (int, error) { s.Lock(); defer s.Unlock(); return s.text.Write(p) }
func (s *said) String() string              { s.Lock(); defer s.Unlock(); return s.text.String() }

func TestControls(t *testing.T) {
	var asked said
	d := network(t)
	s := &service{d: d, turned: map[string]bool{}, mac: mac{pose: func(context.Context, device) (*exec.Cmd, error) {
		cmd := exec.Command("cat")
		cmd.Stdout = &asked
		return cmd, nil
	}}}
	out := make(chan wish, 9)
	text := `{"codec":"hevc","size":99999}
{"pose":"home"}
{"pose":"rm -rf"}
{"pose":"open"}
{"pose":"turn"}
{"pose":"turn"}
no JSON
{"pose":"home"}`
	s.controls(t.Context(), device{Folds: true}, bufio.NewScanner(strings.NewReader(text)), out)
	s.controls(t.Context(), device{}, bufio.NewScanner(strings.NewReader(`{"pose":"open"}`)), out)
	want := "home\nopen\nlandscape-left\nportrait\n"
	for end := time.Now().Add(5 * time.Second); asked.String() != want; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(asked.String())
		}
	}
	b, _ := json.Marshal(<-out)
	if string(b) != `{"maxDimension":4096,"codec":"hevc"}` {
		t.Fatal(string(b))
	}
}
