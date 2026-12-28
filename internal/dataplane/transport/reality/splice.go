package reality

import (
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// spliceLinger is how long a splice whose one direction ended waits for data on the
// other: a client that stays silent once the target closed would otherwise hold both
// connections for good, while an answer still flowing after the client's FIN isn't cut.
var spliceLinger = 5 * time.Second

// spliceWriteTimeout bounds how long a splice's write waits without progress, as nginx's
// send_timeout does: a client that stops reading (a zero window its kernel keeps
// acknowledging) would otherwise hold its splice slot for good, while one that reads
// slowly isn't cut.
var spliceWriteTimeout = 60 * time.Second

// mirror is a connection whose target was dialled at accept, before the ClientHello is
// read, as REALITY's own server does: the client's bytes go on to the target as they
// arrive, and what the target sends, or its closing, reaches the client as it would from
// the site. A prober that stalls is answered when the target answers, not on a timer of
// the listener's.
//
// The target's FIN is passed on as a half-close and the target watched on, so its reset
// (a site that closed whole being sent more) resets the client at once, as the site's own
// would, and a site still reading gets it all. The client's FIN before its hello was whole
// closes both; once spliced, it is a half-close too. Any error but the target's reset
// closes both.
type mirror struct {
	client, target *idleConn
	linger         time.Duration

	mu    sync.Mutex
	state mirrorState
	held  []byte // what the target sent after the hand-off, REALITY's to read

	toClientDone chan struct{} // closed once the target → client direction ended
	fromTarget   chan struct{} // closed once nothing reads the target any more
}

type mirrorState uint8

const (
	gathering mirrorState = iota // reading the hello, forwarding it
	spliced                      // joined to the target for good
	handedOff                    // the hello authenticated: REALITY's
)

func newPair(client, target net.Conn, linger, writeTimeout time.Duration) *mirror {
	return &mirror{
		client:       &idleConn{Conn: client, writeTimeout: writeTimeout},
		target:       &idleConn{Conn: target, writeTimeout: writeTimeout},
		linger:       linger,
		toClientDone: make(chan struct{}),
		fromTarget:   make(chan struct{}),
	}
}

func newMirror(client, target net.Conn, linger, writeTimeout time.Duration) *mirror {
	m := newPair(client, target, linger, writeTimeout)
	go m.copyFromTarget()
	return m
}

// heldBack is how much of a whole ClientHello gather keeps from the target until
// authenticate decided. Without it a fast target answers the hello before REALITY runs,
// and REALITY's target → client goroutine, finding the connection not yet authenticated,
// splices the target's real ServerHello to the authenticated client. REALITY's own
// MirrorConn writes the tail under its lock.
const heldBack = 1

type targetWriteError struct{ error }

func (e targetWriteError) Unwrap() error { return e.error }

// gather reads the first TLS record from the client, forwarding each chunk as it is read,
// so the target sees the client's segments as the site would, except the last heldBack
// bytes of a whole record. Once it is whole, authenticate decides: true hands the
// connection off, the tail still held back.
//
// A read that completes the hello and carries more isn't a dialer's (ours sends nothing
// more until the ServerHello) and is spliced. Only that read counts: later bytes come
// after the decision, which is fine, since the rule is camouflage, not authentication (the
// replay cache and the start rule are). The target speaking or closing first splices too.
func (m *mirror) gather(authenticate func(record []byte) bool) (record []byte, authenticated bool, err error) {
	buf := make([]byte, recordHeaderSize+maxHelloRecord)
	have, need := 0, 0 // need: the whole record's length, once its header is read
	for {
		n, rerr := m.client.Read(buf[have:])
		m.mu.Lock()
		from := have
		have += n
		if m.state == gathering && need == 0 && have >= recordHeaderSize {
			size := int(buf[3])<<8 | int(buf[4])
			if buf[0] != recordTypeHandshake || size > maxHelloRecord {
				m.state = spliced
			}
			need = recordHeaderSize + size
		}
		whole := m.state == gathering && rerr == nil && need > 0 && have == need
		upto := have
		if whole {
			upto = max(from, have-heldBack)
		}
		readTimedOut := isTimeout(rerr)
		if werr := m.forward(buf[from:upto]); werr != nil && (rerr == nil || readTimedOut) {
			rerr, readTimedOut = werr, false
		}
		switch {
		case m.state != gathering:
		case readTimedOut:
			// The read deadline of whoever routes the connection: the hello can no
			// longer authenticate, and the connection stays the target's, whose
			// own timeouts end it.
			m.state = spliced
			rerr = nil
		case rerr != nil:
			m.state = spliced
		case need > 0 && have > need:
			// Decided for the caller's verdict (a replay is still one), spliced
			// whatever it says.
			authenticate(buf[:need])
			m.state = spliced
		case whole:
			// Decided under the lock: copyFromTarget waits, and a target without
			// the tail has nothing to answer yet.
			if authenticate(buf[:have]) {
				m.state = handedOff
			} else {
				m.state = spliced
				rerr = m.forward(buf[upto:have])
			}
		}
		state := m.state
		m.mu.Unlock()
		if state != gathering {
			return buf[:have], state == handedOff, rerr
		}
	}
}

func (m *mirror) forward(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	if _, err := m.target.Write(b); err != nil {
		return targetWriteError{err}
	}
	return nil
}

// copyFromTarget: while the hello is gathered, anything from the target, its FIN
// included, splices the connection; after a hand-off it keeps what it read for REALITY.
func (m *mirror) copyFromTarget() {
	defer close(m.fromTarget)
	buf := make([]byte, relayBuffer)
	n, err := m.target.Read(buf)
	m.mu.Lock()
	if m.state == handedOff {
		m.held = append(m.held, buf[:n]...)
		m.mu.Unlock()
		close(m.toClientDone)
		return
	}
	m.state = spliced
	m.mu.Unlock()
	m.toClient(buf[:n], err)
}

// toClient is the target → client direction of a splice; first is what the target sent
// with err.
func (m *mirror) toClient(first []byte, err error) {
	var werr error
	if len(first) > 0 {
		_, werr = m.client.Write(first)
	}
	if werr == nil && err == nil {
		err, werr = pump(m.client, m.target)
	}
	switch {
	case isReset(werr) || isReset(err):
		m.abortClient()
		m.closeBoth()
	case werr != nil || err != nil && err != io.EOF:
		m.closeBoth()
	default:
		m.endDirection(m.client)
		close(m.toClientDone)
		if targetReset(m.target.Conn) {
			m.abortClient()
		}
		return
	}
	close(m.toClientDone)
}

// splice joins the client → target direction, rerr being the error that ended gather, if
// any. It returns once both directions ended and both connections are closed.
func (m *mirror) splice(rerr error) {
	var werr error
	if rerr == nil {
		rerr, werr = pump(m.target, m.client)
	} else if tw := (targetWriteError{}); errors.As(rerr, &tw) {
		rerr, werr = nil, tw.error
	}
	switch {
	case isReset(werr):
		// What the target sent before its reset, its FIN included, goes to the client
		// first, as far as there is room for it: the site's kernel drops the rest.
		if stalled := m.client.stopWaiting(); !stalled {
			<-m.toClientDone
		}
		m.abortClient()
	case werr != nil || rerr != nil:
		m.closeBoth()
	default:
		m.endDirection(m.target)
	}
	<-m.toClientDone
	m.closeBoth()
	<-m.fromTarget
}

// relayBuffer: the side read from makes progress only once the write to the other
// finished, so behind a client draining slowly, the target's nginx is woken about once per
// relayBuffer drained, while nginx serving that client itself is woken each time about a
// third of its send buffer frees (some 15 KB at the usual starting size). Kept under that,
// nginx's send_timeout cuts no slow reader nginx alone would keep (at 32 KB it cut readers
// below about 0.5 KB/s).
const relayBuffer = 8 << 10

// pump copies src to dst until src's EOF, which is (nil, nil).
func pump(dst, src *idleConn) (rerr, werr error) {
	buf := make([]byte, relayBuffer)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return nil, werr
			}
		}
		switch {
		case err == io.EOF:
			return nil, nil
		case err != nil:
			return err, nil
		}
	}
}

// endDirection half-closes dst after a clean end of its source, so each side's FIN reaches
// the other; the other direction, which reads from dst, ends once dst is idle for m.linger.
func (m *mirror) endDirection(dst *idleConn) {
	if cw, ok := dst.Conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		dst.idleAfter(m.linger)
		return
	}
	m.closeBoth()
}

type idleConn struct {
	net.Conn
	timeout      atomic.Int64 // a time.Duration; 0 is none
	writeTimeout time.Duration
	taking       sync.Mutex  // held from a write that may take the reset until reset says so
	reset        atomic.Bool // a write failed on the peer's reset, no FIN before it
	stalled      atomic.Bool // a write waits for room
	noWaiting    atomic.Bool // a write that would wait fails instead
}

// Read: a socket reports a reset once, so after a write that failed on it, reads end as
// if the peer had sent its FIN.
func (c *idleConn) Read(p []byte) (int, error) {
	if d := time.Duration(c.timeout.Load()); d > 0 {
		_ = c.SetReadDeadline(time.Now().Add(d))
	}
	n, err := c.Conn.Read(p)
	if err == io.EOF {
		c.taking.Lock()
		defer c.taking.Unlock()
		if c.reset.Load() {
			err = syscall.ECONNRESET
		}
	}
	return n, err
}

func (c *idleConn) Write(p []byte) (n int, err error) {
	if c.writeTimeout <= 0 {
		n, err = c.Conn.Write(p)
	} else {
		n, err = c.writeRearming(p)
	}
	if errors.Is(err, syscall.ECONNRESET) { // after a FIN it is EPIPE
		c.reset.Store(true)
	}
	return n, err
}

// stopWaiting has every write that would wait for room fail as reset from now on, and
// reports whether one waits already: that one waits on, until c is closed.
func (c *idleConn) stopWaiting() (stalled bool) {
	c.noWaiting.Store(true)
	return c.stalled.Load()
}

// writeRearmingByDeadline is writeRearming for a connection without a descriptor: a write
// stalls between timeout and twice that after its last progress.
func writeRearmingByDeadline(c net.Conn, p []byte, timeout time.Duration) (int, error) {
	written := 0
	for {
		_ = c.SetWriteDeadline(time.Now().Add(timeout))
		n, err := c.Write(p[written:])
		written += n
		if err == nil || n == 0 || !isTimeout(err) {
			return written, err
		}
	}
}

// idleAfter bounds every read from now on, one already waiting included.
func (c *idleConn) idleAfter(d time.Duration) {
	c.timeout.Store(int64(d))
	_ = c.SetReadDeadline(time.Now().Add(d))
}

func (m *mirror) closeBoth() {
	_ = m.client.Close()
	_ = m.target.Close()
}

// abortClient resets the client, as the site's own reset would reach it.
func (m *mirror) abortClient() {
	if tc, ok := m.client.Conn.(interface{ SetLinger(sec int) error }); ok {
		_ = tc.SetLinger(0)
	}
	_ = m.client.Close()
}

func isReset(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

// spliceJoined splices a pair decided elsewhere, toTarget and toClient sent first. It
// returns once both connections are closed.
func spliceJoined(client, target net.Conn, linger, writeTimeout time.Duration, toTarget, toClient []byte) {
	m := newPair(client, target, linger, writeTimeout)
	m.state = spliced
	go func() {
		defer close(m.fromTarget)
		m.toClient(toClient, nil)
	}()
	m.splice(m.forward(toTarget))
}

// stop returns the target connection, which has all of the hello but its held-back tail,
// and what the target sent after the hand-off, not yet passed on.
func (m *mirror) stop() (net.Conn, []byte) {
	_ = m.target.SetReadDeadline(time.Now())
	<-m.fromTarget
	_ = m.target.SetReadDeadline(time.Time{})
	_ = m.target.SetWriteDeadline(time.Time{})
	return m.target.Conn, m.held
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// handedTarget is the target connection REALITY's server gets from its DialContext. It
// already has the ClientHello but its held-back tail, and REALITY forwards the whole hello
// again: all of it but the tail is dropped, so the target sees it once.
type handedTarget struct {
	net.Conn
	held []byte
	skip int
}

func (c *handedTarget) Read(p []byte) (int, error) {
	if len(c.held) > 0 {
		n := copy(p, c.held)
		c.held = c.held[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}

func (c *handedTarget) Write(p []byte) (int, error) {
	if c.skip > 0 {
		n := min(c.skip, len(p))
		c.skip -= n
		if n == len(p) {
			return n, nil
		}
		m, err := c.Conn.Write(p[n:])
		return n + m, err
	}
	return c.Conn.Write(p)
}

func (c *handedTarget) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Close()
}
