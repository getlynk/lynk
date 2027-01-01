package simulator

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"reflect"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/quic-go/quic-go/qlog"
	"github.com/quic-go/quic-go/qlogwriter"
	"github.com/quic-go/webtransport-go"

	"github.com/getlynk/lynk/internal/site"
)

const packet = 1180 // bytes that fit through Tailscale in one piece

var socket = net.ListenPacket // tests make it lose packets

// pass is good for one page, once and soon. Each has a port and a certificate of its own: a browser
// accepts one that no authority signed when it knows the hash and it lasts at most two weeks.
type pass struct {
	URL   string `json:"url"`
	Hash  string `json:"hash"`
	Token string `json:"token"`
	Folds bool   `json:"folds,omitempty"`
	Back  bool   `json:"back,omitempty"` // Android, which has such a button and gestures at the edge
	Link  string `json:"link,omitempty"` // instead of the rest: the page of x86Sim, which shows it

	Starting bool `json:"starting,omitempty"` // instead of the rest: ask again in a moment
}

func (s *service) pass(ctx context.Context, name string) (pass, error) {
	x, err := s.find(ctx, name)
	if err != nil {
		return pass{}, err
	}
	begin := func() (*stream, error) { return s.stream(s.ctx, x.ID) }
	if s.link != nil && !x.Android {
		at, err := s.link(ctx, s.d.Settings(), s.d.Name, x)
		return pass{Link: at}, err
	}
	if !x.Android {
		engine, err := s.engine(ctx, x.ID)
		if err != nil {
			return pass{}, err
		}
		begin = func() (*stream, error) { return run(engine) }
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return pass{}, err
	}
	from := time.Now().Add(-time.Hour) // clocks differ
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: from, NotAfter: from.Add(13 * 24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		return pass{}, err
	}
	host := s.d.Me().Address
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host == "" { // it would listen everywhere
		return pass{}, errors.New(s.d.Name + " has no address in the network")
	}
	udp, err := socket("udp", net.JoinHostPort(host, "0"))
	if err != nil {
		return pass{}, err
	}
	hash := sha256.Sum256(der)
	p := pass{URL: "https://" + udp.LocalAddr().String() + "/", Hash: base64.StdEncoding.EncodeToString(hash[:]), Token: rand.Text(), Folds: x.Folds, Back: x.Android}

	ctx, cancel := context.WithCancel(s.ctx)
	unused := time.AfterFunc(30*time.Second, cancel)
	taken := make(chan struct{})
	origin := site.PageAddress(s.d.Settings())
	server := &webtransport.Server{
		H3: &http3.Server{
			TLSConfig:  &tls.Config{NextProtos: []string{"h3"}, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}},
			QUICConfig: &quic.Config{InitialPacketSize: 1232, DisablePathMTUDiscovery: true, MaxIdleTimeout: 5 * time.Second},
		},
		// Safari 26 opens no stream before it knows how many it may.
		Config:      &webtransport.Config{MaxIncomingStreams: 1, MaxIncomingData: 1 << 20},
		CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == origin },
	}
	server.H3.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := server.Upgrade(w, r)
		if err != nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		defer c.CloseWithError(0, "")
		stream, lines, ok := hello(ctx, c, p.Token)
		if !ok || !unused.Stop() {
			return
		}
		close(taken)
		defer cancel()
		t := s.begin(x.ID)
		last := func() string {
			defer s.end(x.ID, t)
			return s.show(ctx, x, begin, c, lines, t.over)
		}()
		if last != "" {
			_ = json.NewEncoder(stream).Encode(map[string]string{"bye": last})
			select { // the page leaves once it has read that
			case <-c.Context().Done():
			case <-time.After(time.Second):
			}
		}
	})
	go func() {
		defer udp.Close()
		defer cancel()
		failed := func(err error) { s.d.Log.Error("simulator", "error", err) }
		if err := listen(ctx, server, udp, taken, failed); err != nil && ctx.Err() == nil {
			failed(err)
		}
	}()
	return p, nil
}

func hello(ctx context.Context, c *webtransport.Session, token string) (*webtransport.Stream, *bufio.Scanner, bool) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	stream, err := c.AcceptStream(ctx)
	if err != nil {
		return nil, nil, false
	}
	stream.SetReadDeadline(time.Now().Add(3 * time.Second))
	lines := bufio.NewScanner(stream)
	if !lines.Scan() || subtle.ConstantTimeCompare(lines.Bytes(), []byte(token)) != 1 {
		return nil, nil, false
	}
	stream.SetReadDeadline(time.Time{})
	return stream, lines, true
}

// quic-go sends less after a lost packet, as it should for a download. Here every picture has to leave
// at once or it is late, and rateControl already asks the engine for smaller ones. quic-go has no setting
// for that, so window reaches in from the connection's own loop, which reports each change here.
const sendWindow = 512 * 1232

type windowKey struct{}
type window struct {
	conn   atomic.Pointer[quic.Conn]
	failed func(error)
}

func (w *window) AddProducer() qlogwriter.Recorder { return w }
func (w *window) Close() error                     { return nil }
func (w *window) RecordEvent(e qlogwriter.Event) {
	if _, ok := e.(qlog.MetricsUpdated); ok { // the others come from other goroutines too
		if c := w.conn.Load(); c != nil {
			if err := widen(c); err != nil && w.conn.CompareAndSwap(c, nil) {
				w.failed(err)
			}
		}
	}
}

func widen(c *quic.Conn) error {
	v := reflect.ValueOf(c)
	for _, name := range []string{"sentPacketHandler", "congestion", "congestionWindow"} {
		for v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer {
			v = v.Elem()
		}
		if v.Kind() != reflect.Struct {
			return fmt.Errorf("quic-go changed around %s", name)
		}
		v = v.FieldByName(name)
	}
	if v.Kind() != reflect.Int64 || !v.CanAddr() {
		return fmt.Errorf("quic-go changed its congestion window")
	}
	p := (*int64)(unsafe.Pointer(v.UnsafeAddr()))
	*p = max(*p, sendWindow)
	return nil
}

// listen takes connections until the pass is taken, and keeps that one until the end of ctx.
func listen(ctx context.Context, s *webtransport.Server, udp net.PacketConn, taken <-chan struct{}, failed func(error)) error {
	defer s.Close()
	conf := s.H3.QUICConfig
	conf.EnableDatagrams, conf.EnableStreamResetPartialDelivery, conf.RequireStreamCreditRelease = true, true, true
	conf.Tracer = func(ctx context.Context, _ bool, _ quic.ConnectionID) qlogwriter.Trace {
		return ctx.Value(windowKey{}).(*window)
	}
	tr := &quic.Transport{Conn: udp, ConnContext: func(ctx context.Context, _ *quic.ClientInfo) (context.Context, error) {
		return context.WithValue(ctx, windowKey{}, &window{failed: failed}), nil
	}}
	defer tr.Close()
	l, err := tr.ListenEarly(s.H3.TLSConfig, conf)
	if err != nil {
		return err
	}
	go func() {
		select {
		case <-taken:
		case <-ctx.Done():
		}
		l.Close()
	}()
	for {
		c, err := l.Accept(ctx)
		if errors.Is(err, quic.ErrServerClosed) {
			<-ctx.Done()
			return nil
		}
		if err != nil {
			return err
		}
		c.Context().Value(windowKey{}).(*window).conn.Store(c)
		go s.ServeQUICConn(c)
	}
}
