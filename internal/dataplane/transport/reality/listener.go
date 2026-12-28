package reality

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	xreality "github.com/xtls/reality"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

const (
	targetDialTimeout = 10 * time.Second
	// handshakeTimeout bounds REALITY's handshake, which has no deadline of
	// its own: a dialer holding a credential that stalls there would hold the
	// connection for good.
	handshakeTimeout = 15 * time.Second
)

// detectWait bounds Listen's check of the target's certificate, and then its wait for
// REALITY to learn the target's post-handshake records.
var detectWait = 10 * time.Second

// helloTimeout bounds reading the ClientHello, from accept. What doesn't arrive in time
// stays spliced to the target, whose own timeouts end it, so no timer of the listener's
// shows.
var helloTimeout = 10 * time.Second

// Listen fails unless the target's certificate verifies for every server name and REALITY
// learned the target's post-handshake records first. Without an admission's camouflage,
// a connection is mirrored to the target from accept and, if it fails authentication,
// spliced to it: reality's disguise.
func (t *Transport) Listen(ctx context.Context, cfg transport.ListenConfig, admission transport.Admission) (transport.Listener, error) {
	ln, ls, err := t.openListener(ctx, cfg)
	if err != nil {
		return nil, err
	}
	l := newListener(t, ln, ln.Addr(), ls, admission, helloCheck{t: t, replay: newReplays(ls.window), start: transport.StartedAt(t.now(), t.elapsed)})
	go l.acceptLoop()
	return l, nil
}

// openListener checks that the address can be bound before it checks the target: a
// listener that can't bind never dials the target.
func (t *Transport) openListener(ctx context.Context, cfg transport.ListenConfig) (net.Listener, listenSettings, error) {
	addr, err := netip.ParseAddrPort(cfg.Address)
	if err != nil || !addr.Addr().IsValid() {
		return nil, listenSettings{}, invalid("listen address %q: an IP literal and port", cfg.Address)
	}
	ls, err := parseListen(cfg.Settings)
	if err != nil {
		return nil, ls, err
	}
	lc := net.ListenConfig{Control: t.control}
	network := listenNetwork(addr)
	// Closed at once rather than held through the check: held, the port would
	// take connections it doesn't answer for as long as the check runs
	// (seconds), and a prober would see that.
	probe, err := lc.Listen(ctx, network, addr.String())
	if err != nil {
		return nil, ls, fmt.Errorf("reality: %w", err)
	}
	_ = probe.Close()
	if err := t.checkTarget(ctx, ls); err != nil {
		return nil, ls, err
	}
	ln, err := lc.Listen(ctx, network, addr.String())
	if err != nil {
		return nil, ls, fmt.Errorf("reality: %w", err)
	}
	return ln, ls, nil
}

// listenNetwork binds one address family: on plain "tcp", Go makes a wildcard address one
// dual-stack socket, so 0.0.0.0:p and [::]:p would collide.
func listenNetwork(ap netip.AddrPort) string {
	if ap.Addr().Is4() || ap.Addr().Is4In6() {
		return "tcp4"
	}
	return "tcp6"
}

func (t *Transport) checkTarget(ctx context.Context, ls listenSettings) error {
	// REALITY's detection verifies the target against the system roots, which
	// on Linux and the BSDs crypto/x509 reads from disk once per process, on
	// first use. On a loaded disk that can take longer than the bounds below
	// allow the target.
	if err := readSystemRoots(ctx); err != nil {
		return err
	}
	dest := ls.target.String()
	return t.checks.run(ctx, dest, ls.names, func() error {
		if err := verifyTarget(ctx, dest, ls.names, t.targetRoots, detectWait, t.control); err != nil {
			return err
		}
		return detect(ctx, upstreamRecords{}, dest, ls.names, detectWait)
	})
}

// systemRoots is the process's first read of the system roots; took is for tests.
var systemRoots = struct {
	once sync.Once
	done chan struct{}
	took time.Duration
}{done: make(chan struct{})}

// readSystemRoots returns if ctx ends first, the read going on.
func readSystemRoots(ctx context.Context) error {
	systemRoots.once.Do(func() {
		go func() {
			start := time.Now()
			_, _ = x509.SystemCertPool()
			systemRoots.took = time.Since(start)
			close(systemRoots.done)
		}()
	})
	select {
	case <-systemRoots.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("reality: reading the system roots: %w", context.Cause(ctx))
	}
}

// newListener's ln is nil for a worker's Handoff, which is handed its connections.
func newListener(t *Transport, ln net.Listener, addr net.Addr, ls listenSettings, admission transport.Admission, check helloCheck) *listener {
	l := &listener{
		t:        t,
		ln:       ln,
		addr:     addr,
		settings: ls,
		peers:    admission.Peers,
		camo:     admission.Camouflage,
		check:    check,
		doorway:  newDoorway(t, ls.target),
		accepted: make(chan accepted),
		closed:   make(chan struct{}),
		links:    map[shortID][]*link{},
	}
	links, changed := l.peers.Snapshot()
	l.apply(links)
	go l.watch(changed)
	return l
}

type listener struct {
	t        *Transport
	ln       net.Listener // nil behind a shared listener
	addr     net.Addr
	settings listenSettings
	peers    transport.Peers
	camo     transport.Camouflage // nil: the mirror and splice to the target
	check    helloCheck
	doorway  *doorway // what isn't a link yet, and the splices

	accepted  chan accepted
	closed    chan struct{}
	closeOnce sync.Once

	mu    sync.Mutex
	table table
	links map[shortID][]*link // oldest first, at most linksPerCredential
}

// linksPerCredential: a dialer that replaces a degraded link moves its traffic to the
// new one before it closes the old.
const linksPerCredential = 2

type accepted struct {
	link *link
	peer transport.Identity
}

func (l *listener) Accept(ctx context.Context) (transport.Link, transport.Identity, error) {
	select {
	case a := <-l.accepted:
		return a.link, a.peer, nil
	case <-l.closed:
		return nil, transport.Identity{}, net.ErrClosed
	case <-ctx.Done():
		return nil, transport.Identity{}, ctx.Err()
	}
}

func (l *listener) Addr() net.Addr { return l.addr }

func (l *listener) Close() error {
	var err error
	l.closeOnce.Do(func() {
		close(l.closed)
		if l.ln != nil {
			err = l.ln.Close()
		}
		l.doorway.close()
		l.mu.Lock()
		var links []*link
		for _, lks := range l.links {
			links = append(links, lks...)
		}
		l.mu.Unlock()
		for _, lk := range links {
			lk.close(nil)
		}
	})
	return err
}

func (l *listener) Rejected() []transport.PeerError {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.table.rejected
}

func (l *listener) watch(changed <-chan struct{}) {
	for {
		select {
		case <-changed:
		case <-l.closed:
			return
		}
		var links []transport.PeerLink
		links, changed = l.peers.Snapshot()
		l.apply(links)
	}
}

// apply takes a new table: links that stay pick up their new shaping.
func (l *listener) apply(links []transport.PeerLink) {
	l.mu.Lock()
	prev := l.table.links
	l.mu.Unlock()
	tab := newTable(l.t, links, prev)
	type closing struct {
		link  *link
		cause error
	}
	var toClose []closing
	l.mu.Lock()
	l.table = tab
	for id, lks := range l.links {
		pl, ok := tab.links[id]
		for _, lk := range lks {
			switch {
			case tab.refused[id] != nil:
				toClose = append(toClose, closing{lk, fmt.Errorf("%w: %w", transport.ErrSettingsRefused, tab.refused[id])})
			case !ok || pl.Peer != lk.peer:
				toClose = append(toClose, closing{lk, transport.ErrRevoked})
			default:
				lk.setShaping(pl.Shaping)
			}
		}
	}
	l.mu.Unlock()
	for _, c := range toClose {
		c.link.close(c.cause)
	}
}

func (l *listener) acceptLoop() {
	for {
		conn, err := l.ln.Accept()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			select {
			case <-l.closed:
				return
			default:
			}
			time.Sleep(10 * time.Millisecond) // out of descriptors, say: don't spin
			continue
		}
		go l.serve(conn)
	}
}

func (l *listener) serve(conn net.Conn) {
	if l.camo != nil {
		l.serveCamouflaged(conn)
		return
	}
	var sh sealedHello
	var peer transport.Identity
	_ = conn.SetReadDeadline(time.Now().Add(l.doorway.helloTimeout))
	p, d := l.doorway.decide(conn, func(record []byte) bool {
		var ok bool
		sh, peer, ok = l.authenticate(record)
		return ok
	}, nil)
	if d != passedOn {
		return
	}
	defer l.doorway.live.untrack(conn, p.target)
	ht := &handedTarget{Conn: p.target, held: p.held, skip: len(p.record) - heldBack}
	l.handshake(conn, p.record, sh, peer, func(context.Context, string, string) (net.Conn, error) { return ht, nil })
}

// serveCamouflaged reads the hello whole, or for helloTimeout, before anything is
// dialled.
func (l *listener) serveCamouflaged(conn net.Conn) {
	if !take(l.doorway.mirrors) {
		_ = conn.Close()
		return
	}
	decided := sync.OnceFunc(func() { <-l.doorway.mirrors })
	defer decided()
	if !l.doorway.live.track(conn) {
		_ = conn.Close()
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(l.doorway.helloTimeout))
	record, err := readRecord(conn)
	_ = conn.SetReadDeadline(time.Time{})
	var (
		sh   sealedHello
		peer transport.Identity
		ok   bool
	)
	if err == nil {
		sh, peer, ok = l.authenticate(record)
	}
	decided()
	if !ok {
		l.doorway.live.untrack(conn)
		l.camo.Stream(conn, record)
		return
	}
	defer l.doorway.live.untrack(conn)
	d := &net.Dialer{Control: l.t.control, Timeout: targetDialTimeout}
	l.handshake(conn, record, sh, peer, d.DialContext)
}

func (l *listener) handshake(conn net.Conn, record []byte, sh sealedHello, peer transport.Identity, dial func(ctx context.Context, network, address string) (net.Conn, error)) {
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	tlsConn, err := xreality.Server(context.Background(), &replayConn{Conn: conn, prefix: record}, l.realityConfig(sh, dial))
	if err != nil {
		l.t.log.Warn("diag: handshake", "err", err)
		return // REALITY spliced the connection to the target or closed it
	}
	_ = conn.SetDeadline(time.Time{})
	l.admit(tlsConn, conn, sh.shortID, peer)
}

func (l *listener) authenticate(record []byte) (sealedHello, transport.Identity, bool) {
	sh, peer, v := l.check.check(l.settings, record, l.lookup, nil)
	return sh, peer, v == transport.StreamRouted
}

func (l *listener) lookup(id shortID) (transport.PeerLink, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	pl, ok := l.table.links[id]
	return pl, ok
}

func (ls listenSettings) openHello(record []byte) (*clientHello, sealedHello, bool) {
	h, err := parseHello(record)
	if err != nil || !ls.names[h.serverName] {
		return nil, sealedHello{}, false
	}
	// Every key is tried, whichever opens it: the time says nothing.
	var found sealedHello
	for _, key := range ls.keys {
		if s, err := open(key, h); err == nil {
			found = s
		}
	}
	return h, found, found.key != nil
}

// admit makes an established connection a link and waits for Accept. A refused unsent
// bound is logged without the address: logs may leave the device.
func (l *listener) admit(tlsConn, tcp net.Conn, id shortID, peer transport.Identity) {
	bound, err := l.t.boundUnsent(tcp)
	if err != nil {
		reason := "not an errno"
		var errno syscall.Errno
		if errors.As(err, &errno) {
			reason = errno.Error()
		}
		l.t.log.Warn("reality: closing an accepted connection: its socket refused the unsent bound (unsent_limit_bytes)", "err", reason)
		_ = tlsConn.Close()
		return
	}
	l.mu.Lock()
	pl, ok := l.table.links[id]
	select {
	case <-l.closed:
		ok = false
	default:
	}
	if !ok || pl.Peer != peer {
		l.mu.Unlock()
		bound.gate.close()
		_ = tlsConn.Close()
		return
	}
	lk := l.t.newLink(tlsConn, tcp, pl.Shaping, bound, func(lk *link) { l.forget(id, lk) })
	lk.peer = peer
	var old *link
	lks := append(l.links[id], lk)
	if len(lks) > linksPerCredential {
		old, lks = lks[0], lks[1:]
	}
	l.links[id] = lks
	l.mu.Unlock()
	if old != nil {
		old.close(transport.ErrSuperseded)
	}
	select {
	case l.accepted <- accepted{lk, peer}:
	case <-l.closed:
		lk.close(nil)
	}
}

func (l *listener) forget(id shortID, lk *link) {
	l.mu.Lock()
	defer l.mu.Unlock()
	lks := slices.DeleteFunc(l.links[id], func(x *link) bool { return x == lk })
	if len(lks) == 0 {
		delete(l.links, id)
		return
	}
	l.links[id] = lks
}

func (l *listener) realityConfig(sh sealedHello, dial func(ctx context.Context, network, address string) (net.Conn, error)) *xreality.Config {
	return &xreality.Config{
		DialContext:                 dial,
		Type:                        "tcp",
		Dest:                        l.settings.target.String(),
		ServerNames:                 l.settings.names,
		PrivateKey:                  sh.key.Bytes(),
		MaxTimeDiff:                 l.settings.window,
		ShortIds:                    map[[ShortIDSize]byte]bool{sh.shortID: true},
		SessionTicketsDisabled:      true,
		DynamicRecordSizingDisabled: true, // one write, one record: shaping sizes records
	}
}

var errNoTLS13 = errors.New("doesn't speak TLS 1.3")

// verifyTarget completes a TLS 1.3 handshake with the target for each server name.
// REALITY's own detection stores the same empty result for a target whose certificate
// doesn't verify as for one that can't be reached, and the target would then be imitated
// without its post-handshake records. And REALITY imitates only a TLS 1.3 ServerHello, so
// with a target that doesn't speak it every authenticated handshake would fail.
func verifyTarget(ctx context.Context, dest string, names map[string]bool, roots *x509.CertPool, wait time.Duration, control func(network, address string, c syscall.RawConn) error) error {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for name := range names {
		d := tls.Dialer{
			NetDialer: &net.Dialer{Control: control},
			Config:    &tls.Config{ServerName: name, RootCAs: roots, MinVersion: tls.VersionTLS13},
		}
		c, err := d.DialContext(ctx, "tcp", dest)
		// crypto/tls has no typed error for a version mismatch; both its own and
		// the target's (an alert) say "protocol version".
		if err != nil && strings.Contains(err.Error(), "protocol version") {
			return fmt.Errorf("reality: target %s for %q %w: %w", dest, name, errNoTLS13, err)
		}
		if err != nil {
			return fmt.Errorf("reality: target %s for %q: %w", dest, name, err)
		}
		_ = c.Close()
	}
	return nil
}

// detect has REALITY learn the target's post-handshake records, which its handshake
// imitates, and waits up to wait for it. It fails unless the detection ended for every
// server name and ALPN: left pending, REALITY would hold every authenticated handshake in
// 5-second sleeps for good.
//
// REALITY's detection runs on with no deadline once detect gave up, and stores an empty
// result when it ends if its key still holds a pending one, so it would overwrite a later
// detection's pending key. So detections of a target are serialized, and a key detect gave
// up on is marked stale: a later detect waits for the earlier detection to end, forgets
// its result and detects again.
//
// A result on a stale key isn't yet the detection's last write: it stores the records,
// closes its connection and only then checks for a pending key. So a stale key's result is
// forgotten only once it has stood for staleGrace. Only detect deletes keys, so a result
// seen twice that far apart is the same one.
func detect(ctx context.Context, store recordsStore, dest string, names map[string]bool, wait time.Duration) error {
	dd := detectionOf(dest)
	dd.mu.Lock()
	defer dd.mu.Unlock()
	var keys []string
	for name := range names {
		for alpn := range detectedALPNs {
			keys = append(keys, recordsKey(dest, name, alpn))
		}
	}
	cfg := &xreality.Config{Type: "tcp", Dest: dest, ServerNames: names}
	store.detect(cfg)
	deadline := time.Now().Add(wait)
	for {
		var pending []string
		redetect := false
		now := time.Now()
		for _, key := range keys {
			v, ok := store.load(key)
			if !ok {
				// Only detect deletes keys, holding dd.mu, and store.detect ran
				// since.
				return fmt.Errorf("%w: nothing under %q", errRecordsKeyFormat, key)
			}
			_, done := v.([]int)
			stale, wasStale := dd.stale[key]
			switch {
			case done && wasStale && stale.IsZero():
				dd.stale[key] = now
				pending = append(pending, key)
			case done && wasStale && now.Sub(stale) < staleGrace:
				pending = append(pending, key)
			case done && wasStale:
				store.delete(key)
				delete(dd.stale, key)
				redetect = true
				pending = append(pending, key)
			case !done:
				pending = append(pending, key)
			}
		}
		if len(pending) == 0 {
			return nil
		}
		if redetect {
			store.detect(cfg)
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			earlier := false
			for _, key := range pending {
				if _, wasStale := dd.stale[key]; wasStale {
					earlier = true
				} else {
					dd.stale[key] = time.Time{}
				}
			}
			if earlier {
				return fmt.Errorf("reality: target %s: a detection of its records from an earlier Listen hasn't finished", dest)
			}
			return fmt.Errorf("reality: target %s didn't complete a TLS handshake for every server name in %v", dest, wait)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// staleGrace is far longer than REALITY's detection takes from storing its result to its
// last check of the key.
const staleGrace = time.Second

// recordsStore is where REALITY's detection keeps a target's records; tests fake it.
type recordsStore interface {
	detect(cfg *xreality.Config)
	load(key string) (any, bool)
	delete(key string)
}

type upstreamRecords struct{}

func (upstreamRecords) detect(cfg *xreality.Config) { xreality.DetectPostHandshakeRecordsLens(cfg) }

func (upstreamRecords) load(key string) (any, bool) {
	return xreality.GlobalPostHandshakeRecordsLens.Load(key)
}

func (upstreamRecords) delete(key string) { xreality.GlobalPostHandshakeRecordsLens.Delete(key) }

// errRecordsKeyFormat: the pinned REALITY module's key format changed.
var errRecordsKeyFormat = errors.New("reality: REALITY's records key format changed")

// targetDetection serializes detect for one target. stale has the keys detect gave up on,
// each with when a result was first seen on it (zero: not yet).
type targetDetection struct {
	mu    sync.Mutex
	stale map[string]time.Time
}

var detections = struct {
	mu     sync.Mutex
	byDest map[string]*targetDetection
}{byDest: map[string]*targetDetection{}}

func detectionOf(dest string) *targetDetection {
	detections.mu.Lock()
	defer detections.mu.Unlock()
	dd := detections.byDest[dest]
	if dd == nil {
		dd = &targetDetection{stale: map[string]time.Time{}}
		detections.byDest[dest] = dd
	}
	return dd
}

// detectedALPNs is REALITY's ALPN cases per server name: no ALPN, http/1.1, h2.
const detectedALPNs = 3

// recordsKey is REALITY's key in GlobalPostHandshakeRecordsLens, as record_detect.go
// builds it at the pinned commit; TestRecordsKeyIsREALITYs fails if it changes.
func recordsKey(dest, serverName string, alpn int) string {
	return fmt.Sprintf("%s %s %d", dest, serverName, alpn)
}

// readRecord returns what it consumed on an error too.
func readRecord(conn net.Conn) ([]byte, error) {
	buf := make([]byte, recordHeaderSize, recordHeaderSize+maxHelloRecord)
	if n, err := io.ReadFull(conn, buf); err != nil {
		return buf[:n], err
	}
	size := int(buf[3])<<8 | int(buf[4])
	if buf[0] != recordTypeHandshake || size > maxHelloRecord {
		return buf, errHello
	}
	buf = buf[:recordHeaderSize+size]
	n, err := io.ReadFull(conn, buf[recordHeaderSize:])
	return buf[:recordHeaderSize+n], err
}

// replayConn hands REALITY a connection whose ClientHello, already read, is read again.
// REALITY splices through CloseWrite, so it has one.
type replayConn struct {
	net.Conn
	prefix []byte
}

func (c *replayConn) Read(p []byte) (int, error) {
	if len(c.prefix) > 0 {
		n := copy(p, c.prefix)
		c.prefix = c.prefix[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}

func (c *replayConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Close()
}
