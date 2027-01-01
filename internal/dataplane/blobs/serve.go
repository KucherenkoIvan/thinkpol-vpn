package blobs

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

type listener struct {
	l      net.Listener
	iface  string
	closed atomic.Bool // by listenLoop
	done   chan struct{}
}

// listenLoop reopens listeners that fail to open or stop on their own after
// ListenRetry.
func (s *Service) listenLoop(ctx context.Context) {
	var conns sync.WaitGroup
	active := &activeConns{m: map[net.Conn]struct{}{}}
	ended := make(chan struct{}, 1)
	ls := &blobListeners{
		open: map[netip.AddrPort]*listener{}, retryAt: map[netip.AddrPort]time.Time{},
		retryAfter: s.limits.ListenRetry, log: s.log, listen: s.openListener,
		serve: func(l *listener) { go s.accept(ctx, l, &conns, active, ended) },
	}
	retry := time.NewTimer(time.Hour)
	retry.Stop()
	defer func() {
		retry.Stop()
		ls.closeAll()
		s.listening.Store(nil)
		active.closeAll()
		conns.Wait()
	}()
	for {
		p := s.snapshot()
		now := time.Now()
		want := map[netip.AddrPort]bool{}
		for _, a := range p.Listen {
			want[netip.AddrPortFrom(a, Port)] = true
		}
		ls.prune(want, p.Interface, now)
		next := ls.openWanted(want, p.Interface, now)
		open := slices.Collect(maps.Keys(ls.open))
		s.listening.Store(&open)
		if !next.IsZero() {
			retry.Reset(time.Until(next))
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wakeListen:
			clear(ls.retryAt) // what comes after an Apply has its addresses in place
		case <-retry.C:
		case <-ended:
		}
	}
}

// Listens is whether the service has its port at one of the node's overlay addresses. Any
// goroutine may ask, for each packet.
func (s *Service) Listens(a netip.Addr) bool {
	open := s.listening.Load()
	return open != nil && slices.Contains(*open, netip.AddrPortFrom(a, Port))
}

// close marks l closed first, so its end isn't taken for a failure.
func (l *listener) close() {
	l.closed.Store(true)
	_ = l.l.Close()
	<-l.done
}

// blobListeners' retryAt is when to open again those that failed to open or
// stopped on their own.
type blobListeners struct {
	open       map[netip.AddrPort]*listener
	retryAt    map[netip.AddrPort]time.Time
	retryAfter time.Duration
	log        *slog.Logger
	listen     func(addr netip.AddrPort, iface string) (net.Listener, error)
	serve      func(*listener)
}

func (b *blobListeners) closeAll() {
	for _, l := range b.open {
		l.close()
	}
}

func (b *blobListeners) prune(want map[netip.AddrPort]bool, iface string, now time.Time) {
	for addr, l := range b.open {
		switch {
		case !want[addr] || l.iface != iface:
			l.close()
			delete(b.open, addr)
		case isDone(l.done):
			delete(b.open, addr)
			b.retryAt[addr] = now.Add(b.retryAfter)
		}
	}
	for addr := range b.retryAt {
		if !want[addr] {
			delete(b.retryAt, addr)
		}
	}
}

// openWanted returns when the earliest pending retry is due (zero: none is).
func (b *blobListeners) openWanted(want map[netip.AddrPort]bool, iface string, now time.Time) time.Time {
	open, retryAt := b.open, b.retryAt
	var next time.Time
	for addr := range want {
		if open[addr] != nil {
			continue
		}
		if at, ok := retryAt[addr]; ok && now.Before(at) {
			if next.IsZero() || at.Before(next) {
				next = at
			}
			continue
		}
		ln, err := b.listen(addr, iface)
		if err != nil {
			at := now.Add(b.retryAfter)
			retryAt[addr] = at
			if next.IsZero() || at.Before(next) {
				next = at
			}
			b.log.Warn("blob service: listening failed, retrying", "address", addr, "in", b.retryAfter, "err", err)
			continue
		}
		delete(retryAt, addr)
		l := &listener{l: ln, iface: iface, done: make(chan struct{})}
		open[addr] = l
		b.serve(l)
	}
	return next
}

func isDone(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (s *Service) openListener(addr netip.AddrPort, iface string) (net.Listener, error) {
	if s.net.Listen != nil {
		return s.net.Listen(addr)
	}
	lc := net.ListenConfig{Control: bindTo(iface)}
	return lc.Listen(context.Background(), "tcp", addr.String()) //archcheck:ignore logic-reaches-host its one way in, which tests replace
}

type activeConns struct {
	mu     sync.Mutex
	m      map[net.Conn]struct{}
	closed bool
}

func (a *activeConns) add(c net.Conn) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return false
	}
	a.m[c] = struct{}{}
	return true
}

func (a *activeConns) remove(c net.Conn) {
	a.mu.Lock()
	delete(a.m, c)
	a.mu.Unlock()
}

func (a *activeConns) closeAll() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	for c := range a.m {
		_ = c.Close()
	}
}

func (s *Service) accept(ctx context.Context, l *listener, conns *sync.WaitGroup, active *activeConns, ended chan struct{}) {
	for {
		c, err := l.l.Accept()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			// Closed before done, so a retry can bind the address again.
			_ = l.l.Close()
			close(l.done)
			if !l.closed.Load() {
				s.log.Warn("blob service: a listener stopped, reopening", "address", l.l.Addr(), "in", s.limits.ListenRetry, "err", err)
				signal(ended)
			}
			return
		}
		if !active.add(c) {
			_ = c.Close()
			continue
		}
		conns.Add(1)
		go func() {
			defer conns.Done()
			defer active.remove(c)
			defer func() { _ = c.Close() }()
			s.serveConn(ctx, c)
		}()
	}
}

// remoteAddr is, inside the tunnel, the overlay address WireGuard authenticated.
func remoteAddr(c net.Conn) netip.Addr {
	if a, ok := c.RemoteAddr().(*net.TCPAddr); ok {
		return a.AddrPort().Addr().Unmap()
	}
	return netip.Addr{}
}

// peerOfLocked: the plan is the access control, and this is the one place it is
// asked: when a connection is admitted and before each chunk it is sent. So an
// address a new map drops or gives to another peer gets no chunk after the new
// plan is in, and its connection is reset (abort), so nothing already buffered
// reaches it either.
func (s *Service) peerOfLocked(remote netip.Addr) (string, bool) {
	key, ok := s.peerOf[remote]
	return key, ok
}

func (s *Service) stillPeer(remote netip.Addr, key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.peerOfLocked(remote)
	return ok && k == key
}

var errNotPeer = errors.New("blobs: not a peer")

// admit refuses a remote that is no peer: through the tunnel every source is a
// peer's overlay address (WireGuard's allowed IPs), so anything else came from
// elsewhere (a process on the node itself) and gets nothing.
func (s *Service) admit(remote netip.Addr) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key, ok := s.peerOfLocked(remote)
	if !ok {
		s.st.NotPeer++
		return "", errNotPeer
	}
	if s.nconns >= s.limits.MaxConns || s.conns[key] >= s.limits.MaxConnsPerPeer {
		s.st.Busy++
		return "", errBusy
	}
	s.nconns++
	s.conns[key]++
	return key, nil
}

func (s *Service) release(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nconns--
	if s.conns[key]--; s.conns[key] <= 0 {
		delete(s.conns, key)
	}
}

func (s *Service) serveConn(ctx context.Context, c net.Conn) {
	remote := remoteAddr(c)
	_ = c.SetDeadline(time.Now().Add(s.limits.IdleTimeout))
	key, err := s.admit(remote)
	switch {
	case errors.Is(err, errNotPeer):
		return // closed without a word
	case err != nil:
		_, _ = c.Write([]byte{byte(statusBusy)})
		return
	}
	release := sync.OnceFunc(func() { s.release(key) })
	defer release()

	q := &question{conn: c, remote: remote, peer: key, release: release}
	if _, err := io.ReadFull(c, q.head[:]); err != nil {
		return
	}
	a, ok := s.answer[[3]byte(q.head[:3])]
	if !ok || q.head[3] != protocolVersion {
		_, _ = c.Write([]byte{byte(statusBadRequest)})
		return
	}
	a.serve(s, ctx, q)
}

func (s *Service) serveBlob(ctx context.Context, q *question) {
	req := decodeRequest(q.head)
	rest, ok := s.findBlob(q.conn, req)
	if !ok {
		return
	}
	// A peer that reads slowly holds its slot no longer than a transfer
	// at the minimum rate (or its share of the serving rate) takes.
	rate := min(s.limits.MinRate, max(1, s.limits.ServeRate/int64(s.limits.MaxConns)))
	tctx, cancel := context.WithTimeout(ctx, s.limits.transferTimeout(uint64(len(rest)), rate))
	defer cancel()
	ctx = tctx
	stop := context.AfterFunc(ctx, func() { _ = q.conn.Close() })
	defer stop()
	if !s.send(ctx, q.conn, q.remote, q.peer, rest, func() { _ = q.conn.SetDeadline(time.Now().Add(s.limits.IdleTimeout)) }) {
		return
	}
	s.count(func(st *Status) { st.Served++ })
	s.log.Debug("blob served", "blob", hex.EncodeToString(req.sha256[:6]), "peer", q.remote)
}

// findBlob answers c itself when the request can't be served, and returns
// false.
func (s *Service) findBlob(c net.Conn, req request) ([]byte, bool) {
	s.mu.Lock()
	data, ok := s.data[req.sha256]
	if !ok {
		s.st.NotHere++
	}
	s.mu.Unlock()
	switch {
	case !ok:
		_, _ = c.Write([]byte{byte(statusNotHere)})
		return nil, false
	case req.offset > uint64(len(data)):
		_, _ = c.Write([]byte{byte(statusBadRequest)})
		return nil, false
	}
	return data[req.offset:], true
}

// send answers statusOK with rest, and returns false if it stopped short.
func (s *Service) send(ctx context.Context, c net.Conn, remote netip.Addr, key string, rest []byte, idle func()) bool {
	var head [responseHeaderSize]byte
	head[0] = byte(statusOK)
	binary.BigEndian.PutUint64(head[1:], uint64(len(rest)))
	if _, err := c.Write(head[:]); err != nil {
		return false
	}
	return s.sendBytes(ctx, c, remote, key, rest, idle)
}

func (s *Service) sendBytes(ctx context.Context, c net.Conn, remote netip.Addr, key string, rest []byte, idle func()) bool {
	const chunk = 16 << 10
	for len(rest) > 0 {
		n := min(chunk, len(rest))
		if err := s.rate.wait(ctx, n); err != nil {
			return false
		}
		if !s.stillPeer(remote, key) {
			abort(c)
			return false
		}
		idle()
		if _, err := c.Write(rest[:n]); err != nil {
			return false
		}
		rest = rest[n:]
		s.count(func(st *Status) { st.ServedBytes += uint64(n) })
	}
	return true
}

// abort closes c with a reset where it can (no linger), so what is still
// buffered for the peer is dropped instead of delivered.
func abort(c net.Conn) {
	if l, ok := c.(interface{ SetLinger(sec int) error }); ok {
		_ = l.SetLinger(0)
	}
	_ = c.Close()
}

// limiter is a token bucket shared by every transfer, in bytes per second.
type limiter struct {
	mu     sync.Mutex
	rate   float64
	burst  float64
	tokens float64
	last   time.Time
	now    func() time.Time
}

func newLimiter(rate int64, now func() time.Time) *limiter {
	burst := float64(min(rate, 64<<10))
	return &limiter{rate: float64(rate), burst: burst, tokens: burst, last: now(), now: now}
}

// wait may take the bucket into debt, which later callers wait out.
func (l *limiter) wait(ctx context.Context, n int) error {
	l.mu.Lock()
	now := l.now()
	l.tokens = min(l.burst, l.tokens+now.Sub(l.last).Seconds()*l.rate)
	l.last = now
	l.tokens -= float64(n)
	debt := -l.tokens
	l.mu.Unlock()
	if debt <= 0 {
		return nil
	}
	t := time.NewTimer(time.Duration(debt / l.rate * float64(time.Second)))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
