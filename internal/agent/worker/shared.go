package worker

import (
	"fmt"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// SharedListener is one of the supervisor's public listeners; it brings only
// what the supervisor authenticated as this space's.
type SharedListener struct {
	// ID is never reused for another listener.
	ID        uint32
	Transport string
	Stream    bool
	Address   string
	Handoff   []byte
	// Done is closed when the supervisor no longer has the listener.
	Done <-chan struct{}

	packets *forwardedConn
	streams chan transport.StreamHandoff
}

// Listen is the worker's counterpart of Transport.Listen. Call it once per
// listener: closing what it returns is final.
func (l SharedListener) Listen(reg *transport.Registry, admission transport.Admission) (transport.Listener, error) {
	t, ok := reg.Get(l.Transport)
	if !ok {
		return nil, fmt.Errorf("worker: shared listener %d: unknown transport %q", l.ID, l.Transport)
	}
	if !l.Stream {
		pt, ok := t.(transport.PacketRoutable)
		if !ok {
			return nil, fmt.Errorf("worker: shared listener %d: %s isn't a datagram transport behind a shared listener", l.ID, l.Transport)
		}
		return pt.ListenForwarded(l.packets, admission)
	}
	st, ok := t.(transport.StreamRoutable)
	if !ok {
		return nil, fmt.Errorf("worker: shared listener %d: %s isn't a stream transport behind a shared listener", l.ID, l.Transport)
	}
	hl, err := st.Handoff(l.Address, l.Handoff, admission)
	if err != nil {
		return nil, err
	}
	go func() {
		for {
			select {
			case <-l.Done:
				_ = hl.Close()
				return
			case s := <-l.streams:
				hl.ServeStream(s)
			}
		}
	}()
	return hl, nil
}

type SharedDrops struct {
	// QueueFull: the listener's reader fell behind.
	QueueFull uint64
	// UnknownListener: the worker doesn't have the listener (any more), or
	// it is of the wrong kind.
	UnknownListener uint64
}

const (
	forwardedQueue = 1024
	streamQueue    = 64
)

type replySender interface {
	SendDatagrams(*ipc.Datagrams) error
}

type sharedListeners struct {
	send replySender

	queueFull, unknownListener atomic.Uint64

	mu   sync.Mutex
	byID atomic.Pointer[map[uint32]*sharedEntry]
}

type sharedEntry struct {
	l       SharedListener
	packets *forwardedConn
	streams chan transport.StreamHandoff
	done    chan struct{}
	closing sync.Once
}

func newSharedListeners(send replySender) *sharedListeners {
	s := &sharedListeners{send: send}
	s.byID.Store(&map[uint32]*sharedEntry{})
	return s
}

// The supervisor never reuses an id, so an entry with the same id stays.
func (s *sharedListeners) update(ls []ipc.Listener) []SharedListener {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := *s.byID.Load()
	next := make(map[uint32]*sharedEntry, len(ls))
	out := make([]SharedListener, 0, len(ls))
	for _, l := range ls {
		e := old[l.ID]
		if e == nil {
			e = newSharedEntry(l, s.send, &s.queueFull)
		}
		next[l.ID] = e
		out = append(out, e.l)
	}
	s.byID.Store(&next)
	for id, e := range old {
		if next[id] == nil {
			e.close()
		}
	}
	return out
}

func newSharedEntry(l ipc.Listener, send replySender, queueFull *atomic.Uint64) *sharedEntry {
	e := &sharedEntry{done: make(chan struct{})}
	e.l = SharedListener{ID: l.ID, Transport: l.Transport, Stream: l.Stream, Address: l.Address, Handoff: l.Handoff, Done: e.done}
	if l.Stream {
		e.streams = make(chan transport.StreamHandoff, streamQueue)
		e.l.streams = e.streams
	} else {
		e.packets = newForwardedConn(l, send, e.done, queueFull)
		e.l.packets = e.packets
	}
	return e
}

func (s *sharedListeners) drops() SharedDrops {
	return SharedDrops{QueueFull: s.queueFull.Load(), UnknownListener: s.unknownListener.Load()}
}

func (e *sharedEntry) close() {
	e.closing.Do(func() { close(e.done) })
}

func (s *sharedListeners) datagrams(payload []byte) error {
	return ipc.EachRun(payload, func(h ipc.DatagramHeader, ds [][]byte) {
		e := (*s.byID.Load())[h.Listener]
		if e == nil || e.packets == nil {
			s.unknownListener.Add(uint64(len(ds)))
			return
		}
		from := net.UDPAddrFromAddrPort(h.Remote)
		for _, d := range ds {
			e.packets.deliver(transport.Datagram{B: d, From: from})
		}
	})
}

func (s *sharedListeners) stream(listener uint32, h transport.StreamHandoff) {
	e := (*s.byID.Load())[listener]
	if e == nil || e.streams == nil {
		s.unknownListener.Add(1)
		h.Close()
		return
	}
	select {
	case <-e.done:
		s.unknownListener.Add(1)
		h.Close()
	case e.streams <- h:
	default:
		s.queueFull.Add(1)
		h.Close()
	}
}

// forwardedConn is a worker's view of one public datagram socket: replies go
// back to the supervisor, out through the public socket.
type forwardedConn struct {
	id        uint32
	local     net.Addr
	send      replySender
	in        chan transport.Datagram
	read      []transport.Datagram
	done      <-chan struct{} // the listener went
	closed    chan struct{}
	closeOnce sync.Once
	dropped   *atomic.Uint64
}

func newForwardedConn(l ipc.Listener, send replySender, done <-chan struct{}, dropped *atomic.Uint64) *forwardedConn {
	var local net.Addr = &net.UDPAddr{}
	if ap, err := netip.ParseAddrPort(l.Address); err == nil {
		local = net.UDPAddrFromAddrPort(ap)
	}
	return &forwardedConn{id: l.ID, local: local, send: send, in: make(chan transport.Datagram, forwardedQueue), done: done, closed: make(chan struct{}), dropped: dropped}
}

// deliver takes ownership of d.B.
func (fc *forwardedConn) deliver(d transport.Datagram) {
	if fc.isClosed() {
		return
	}
	select {
	case fc.in <- d:
	default:
		fc.dropped.Add(1)
	}
}

func (fc *forwardedConn) isClosed() bool {
	select {
	case <-fc.done:
		return true
	case <-fc.closed:
		return true
	default:
		return false
	}
}

func (fc *forwardedConn) ReadBatch() ([]transport.Datagram, error) {
	if fc.isClosed() {
		return nil, net.ErrClosed
	}
	select {
	case <-fc.done:
		return nil, net.ErrClosed
	case <-fc.closed:
		return nil, net.ErrClosed
	case d := <-fc.in:
		fc.read = append(fc.read[:0], d)
	}
	for range min(len(fc.in), 64) {
		fc.read = append(fc.read, <-fc.in)
	}
	return fc.read, nil
}

var messages = sync.Pool{New: func() any { return new(ipc.Datagrams) }}

func (fc *forwardedConn) WriteBatch(ds [][]byte, to net.Addr) error {
	if fc.isClosed() {
		return net.ErrClosed
	}
	ua, ok := to.(*net.UDPAddr)
	if !ok {
		return fmt.Errorf("worker: can't send to a %T", to)
	}
	h := ipc.DatagramHeader{Listener: fc.id, Remote: ua.AddrPort()}
	m := messages.Get().(*ipc.Datagrams)
	defer messages.Put(m)
	m.Reset()
	for _, d := range ds {
		if m.Add(h, d) {
			continue
		}
		if err := fc.send.SendDatagrams(m); err != nil {
			return err
		}
		m.Reset()
		m.Add(h, d)
	}
	return fc.send.SendDatagrams(m)
}

func (fc *forwardedConn) Close() error {
	fc.closeOnce.Do(func() { close(fc.closed) })
	return nil
}

func (fc *forwardedConn) LocalAddr() net.Addr { return fc.local }
