package reality

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"math/big"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
	transportv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/transport/v1"
)

const serverName = "www.example.net"

// target is a local TLS 1.3 site, the camouflage target REALITY imitates:
// it answers any ClientHello for serverName with the self-signed
// targetCert, records every byte each connection sends it, and answers
// "site" to a line of input after the handshake. A connection idle for its
// idle timeout is closed. What follows a failed handshake is failed's,
// given the connection and a reader that records; nil reads on until the
// far end closes. With greeting, it writes each of greeting first, as an
// h2 site sends its SETTINGS once the handshake is done: records REALITY
// learns as the target's post-handshake records.
type target struct {
	ln       net.Listener
	cert     *x509.Certificate
	idle     time.Duration
	failed   func(c *net.TCPConn, r io.Reader)
	greeting [][]byte

	mu    sync.Mutex
	conns []*recorder
	news  chan struct{} // closed and replaced at each connection and each read
}

var (
	sharedTarget     *target
	sharedTargetErr  error
	sharedTargetOnce sync.Once
)

// theTarget is one target for the whole test binary: REALITY learns a
// target's records once per process.
func theTarget(t testing.TB) *target {
	t.Helper()
	sharedTargetOnce.Do(func() { sharedTarget, sharedTargetErr = startTarget("127.0.0.1:0", 10*time.Second, nil) })
	if sharedTargetErr != nil {
		t.Fatal(sharedTargetErr)
	}
	return sharedTarget
}

// startedLongAgo has tr's listeners and routers read their start as
// MaxClockSkew earlier than it was, so their start rule refuses nothing:
// for tests of the time window with a dialer whose clock is behind.
func startedLongAgo(tr *Transport) *Transport {
	tr.elapsed = func(start, now time.Time) time.Duration { return now.Sub(start) + transport.MaxClockSkew }
	return tr
}

// newTargetAt starts a target listening on address.
func newTargetAt(t testing.TB, address string) *target {
	t.Helper()
	tg, err := startTarget(address, 10*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tg.ln.Close() })
	return tg
}

// newGreetingTarget starts a target on loopback that writes greeting
// once each handshake is done.
func newGreetingTarget(t testing.TB, greeting ...[]byte) *target {
	t.Helper()
	tg, err := startTarget("127.0.0.1:0", time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	tg.mu.Lock()
	tg.greeting = greeting
	tg.mu.Unlock()
	t.Cleanup(func() { _ = tg.ln.Close() })
	return tg
}

// newIdleTarget starts a target on loopback whose connections end after
// idle, failed handling those whose handshake failed.
func newIdleTarget(t testing.TB, idle time.Duration, failed func(c *net.TCPConn, r io.Reader)) *target {
	t.Helper()
	tg, err := startTarget("127.0.0.1:0", idle, failed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tg.ln.Close() })
	return tg
}

// targetCert is every target's certificate, self-signed for serverName;
// targetRoots trusts it (Options.TrustTargetRoots).
var targetCert, targetRoots = func() (tls.Certificate, *x509.CertPool) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		DNSNames:     []string{serverName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		panic(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: cert}, roots
}()

// newTransport is New trusting the targets' certificate.
func newTransport(o Options) *Transport {
	o.TrustTargetRoots = targetRoots
	return New(o)
}

func startTarget(address string, idle time.Duration, failed func(c *net.TCPConn, r io.Reader)) (*target, error) {
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	tg := &target{ln: ln, cert: targetCert.Leaf, idle: idle, failed: failed, news: make(chan struct{})}
	cfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{targetCert},
		NextProtos:   []string{"h2", "http/1.1"},
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go tg.serve(c, cfg)
		}
	}()
	return tg, nil
}

func (tg *target) serve(c net.Conn, cfg *tls.Config) {
	rec := &recorder{Conn: c, tg: tg, done: make(chan struct{})}
	defer func() {
		_ = c.Close()
		close(rec.done)
	}()
	_ = c.SetDeadline(time.Now().Add(tg.idle))
	tg.mu.Lock()
	tg.conns = append(tg.conns, rec)
	tg.changedLocked()
	greeting := tg.greeting
	tg.mu.Unlock()
	tc := tls.Server(rec, cfg)
	if err := tc.Handshake(); err != nil {
		if tg.failed != nil {
			tg.failed(c.(*net.TCPConn), rec)
			return
		}
		_, _ = io.Copy(io.Discard, rec)
		return
	}
	for _, g := range greeting {
		if _, err := tc.Write(g); err != nil {
			return
		}
	}
	buf := make([]byte, 64)
	if _, err := tc.Read(buf); err == nil {
		_, _ = tc.Write([]byte("site"))
	}
}

func (tg *target) addr() string { return tg.ln.Addr().String() }

// received reports what each connection the target has had so far sent
// it.
func (tg *target) received() [][]byte {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	out := make([][]byte, len(tg.conns))
	for i, r := range tg.conns {
		out[i] = r.bytes()
	}
	return out
}

func (tg *target) changedLocked() {
	close(tg.news)
	tg.news = make(chan struct{})
}

// await waits for a connection to the target to have sent it what is says,
// and returns it, or nil after 5 s.
func (tg *target) await(is func(sent []byte) bool) *recorder {
	deadline := time.After(5 * time.Second)
	for {
		tg.mu.Lock()
		conns, news := slices.Clone(tg.conns), tg.news
		tg.mu.Unlock()
		for _, r := range conns {
			if is(r.bytes()) {
				return r
			}
		}
		select {
		case <-news:
		case <-deadline:
			return nil
		}
	}
}

// receivedExactly waits for a connection to the target to have sent it
// exactly stream, and reports whether one did.
func (tg *target) receivedExactly(stream []byte) bool { return tg.connWith(stream) != nil }

// connWith waits for a connection to the target to have sent it exactly
// stream, and returns it, or nil.
func (tg *target) connWith(stream []byte) *recorder {
	return tg.await(func(sent []byte) bool { return bytes.Equal(sent, stream) })
}

// recorder keeps what was read from a connection.
type recorder struct {
	net.Conn
	tg   *target
	mu   sync.Mutex
	buf  []byte
	done chan struct{} // closed once the target is done with the connection
}

func (r *recorder) Read(p []byte) (int, error) {
	n, err := r.Conn.Read(p)
	r.mu.Lock()
	if len(r.buf) < 1<<15 {
		r.buf = append(r.buf, p[:n]...)
	}
	r.mu.Unlock()
	r.tg.mu.Lock()
	r.tg.changedLocked()
	r.tg.mu.Unlock()
	return n, err
}

func (r *recorder) bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return bytes.Clone(r.buf)
}

// keys is a listener's key pair.
type keys struct{ private, public []byte }

func newKeys(t testing.TB) keys {
	t.Helper()
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return keys{k.Bytes(), k.PublicKey().Bytes()}
}

func mustMarshal(t testing.TB, m proto.Message) []byte {
	t.Helper()
	b, err := proto.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func listenSettingsFor(t testing.TB, k keys, tg *target, window uint32) []byte {
	t.Helper()
	return mustMarshal(t, &transportv1.RealityListenSettings{
		PrivateKey: k.private, Target: tg.addr(), ServerNames: []string{serverName}, TimeWindowS: window,
	})
}

func dialSettingsFor(t testing.TB, k keys) []byte {
	t.Helper()
	return mustMarshal(t, &transportv1.RealityDialSettings{ServerName: serverName, PublicKey: k.public})
}

// shortIDs makes a credential and its verifier: the same 8 random bytes.
func shortIDs() (credential, verifier []byte) {
	id := make([]byte, ShortIDSize)
	_, _ = rand.Read(id)
	return id, id
}

// tap is a TCP man in the middle in front of an address: it passes
// connections through and keeps what each dialer sent, and what it was
// answered.
type tap struct {
	ln      net.Listener
	address string

	mu      sync.Mutex
	streams []*bytes.Buffer
	answers []*bytes.Buffer
}

func newTap(t *testing.T, address string) *tap {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	tp := &tap{ln: ln, address: address}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", address)
			if err != nil {
				_ = c.Close()
				continue
			}
			buf, answer := &bytes.Buffer{}, &bytes.Buffer{}
			tp.mu.Lock()
			tp.streams = append(tp.streams, buf)
			tp.answers = append(tp.answers, answer)
			tp.mu.Unlock()
			go func() {
				_, _ = io.Copy(recordThenForward{&tp.mu, buf, up}, c)
				_ = up.Close()
			}()
			go func() { _, _ = io.Copy(recordThenForward{&tp.mu, answer, c}, up); _ = c.Close() }()
		}
	}()
	return tp
}

func (tp *tap) addr() string { return tp.ln.Addr().String() }

// captured is what each dialer sent through the tap so far.
func (tp *tap) captured() [][]byte { return tp.copies(tp.streams) }

// answered is what each dialer was sent through the tap so far.
func (tp *tap) answered() [][]byte { return tp.copies(tp.answers) }

func (tp *tap) copies(bufs []*bytes.Buffer) [][]byte {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	out := make([][]byte, len(bufs))
	for i, b := range bufs {
		out[i] = bytes.Clone(b.Bytes())
	}
	return out
}

// replay sends each stream captured so far again, whole, on a new
// connection to the address, and returns them.
func (tp *tap) replay(t *testing.T) [][]byte {
	t.Helper()
	streams := tp.captured()
	for _, s := range streams {
		c, err := net.Dial("tcp", tp.address)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write(s)
		t.Cleanup(func() { _ = c.Close() })
	}
	return streams
}

// interpose is the suite's Interpose: a tap whose replay is the suite's.
func interpose(t *testing.T, address string) (string, func()) {
	t.Helper()
	tp := newTap(t, address)
	return tp.addr(), func() { tp.replay(t) }
}

// recordThenForward keeps each chunk before passing it on, so whatever
// the far end has read is already in the capture: a test that reads the
// capture once the far end got the last chunk sees that chunk too. What
// the forward didn't take is dropped from the capture again.
type recordThenForward struct {
	mu  *sync.Mutex
	rec *bytes.Buffer
	to  io.Writer
}

func (w recordThenForward) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.rec.Write(p)
	w.mu.Unlock()
	n, err := w.to.Write(p)
	if n < len(p) {
		w.mu.Lock()
		w.rec.Truncate(w.rec.Len() - (len(p) - n))
		w.mu.Unlock()
	}
	return n, err
}

func harness(t *testing.T, tr *Transport, s transport.Shaping) transporttest.Harness {
	t.Helper()
	tg := theTarget(t)
	k := newKeys(t)
	return transporttest.Harness{
		Listen: func(t *testing.T, addr string, peers transport.Peers, camouflage transport.Camouflage) (transport.Listener, transporttest.Endpoint) {
			t.Helper()
			if addr == "" {
				addr = "127.0.0.1:0"
			}
			l, err := tr.Listen(t.Context(), transport.ListenConfig{Address: addr, Settings: listenSettingsFor(t, k, tg, 0)},
				transport.Admission{Peers: peers, Camouflage: camouflage})
			logSystemRootsRead(t)
			if err != nil {
				t.Fatal(err)
			}
			return l, transporttest.Endpoint{Address: l.Addr().String(), Settings: dialSettingsFor(t, k)}
		},
		Dialer:      tr.Dialer(),
		Credentials: shortIDs,
		Interpose:   interpose,
		Shaping:     s,
		Refused:     refused,
		Transport:   tr,
		KeepsTwo:    true,
	}
}

var systemRootsLogged atomic.Bool

// logSystemRootsRead logs, once per process, how long Listen's first read
// of the system roots took: the read TP-253 moved out of Listen's bounds,
// which is ruled out as the cause if Delivery's "didn't complete" recurs.
func logSystemRootsRead(t *testing.T) {
	select {
	case <-systemRoots.done:
		if systemRootsLogged.CompareAndSwap(false, true) {
			t.Logf("the first read of the system roots took %v", systemRoots.took)
		}
	default:
	}
}

// Shapings reality can't honour.
var refused = []transport.Shaping{
	{BatchWindow: time.Millisecond},
	{Jitter: time.Millisecond},
	{CoverInterval: time.Second},
	{Padding: transport.Padding{Mode: transport.PadRandom, Max: MaxRandomPadding + 1}},
	{Padding: transporttest.Buckets(1280, maxUnit+1)},
}
