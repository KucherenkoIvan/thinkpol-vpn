package udp

import (
	"context"
	"crypto/cipher"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

const (
	acceptQueue = 64
	linkQueue   = 256
)

// Listener accepts udp links on one packet socket. It never answers a datagram
// that fails authentication; those go to the camouflage. The accept inbox is its
// lifecycle: it closes first, so a closing listener never hands out a link from
// Accept.
type Listener struct {
	t     *Transport
	pc    transport.BatchConn
	peers transport.Peers
	camo  transport.Camouflage

	accept *transport.Inbox[*serverLink]
	admitLadder
	meter transport.SendMeter

	mu      sync.Mutex
	set     *peerSet
	table   *senderHistories
	flows   map[string]*flow // by secret
	scratch []byte           // packets are opened here, so camouflage sees datagrams intact

	closeOnce sync.Once
	closeErr  error
}

// flow is the listener's state for one credential's link. The sender history is
// the listener table's, so it outlives the link and a settings change doesn't
// reopen the replay filter.
type flow struct {
	entry atomic.Pointer[peerEntry]
	link  *serverLink // nil until a datagram opens one
}

func newListener(t *Transport, pc transport.BatchConn, peers transport.Peers, camouflage transport.Camouflage, start transport.StartRule) *Listener {
	l := &Listener{
		t:           t,
		pc:          pc,
		peers:       peers,
		camo:        transport.OrDrop(camouflage),
		accept:      transport.NewInbox[*serverLink](acceptQueue),
		admitLadder: admitLadder{start: start},
		table:       newSenderHistories(),
		flows:       make(map[string]*flow),
		scratch:     make([]byte, 0, maxDatagram),
	}
	links, changed := peers.Snapshot()
	l.reindex(links)
	go l.watchPeers(changed)
	go l.readLoop()
	return l
}

// Accept returns a link when the first datagram of its credential arrives.
func (l *Listener) Accept(ctx context.Context) (transport.Link, transport.Identity, error) {
	sl, err := l.accept.Recv(ctx)
	if err != nil {
		return nil, transport.Identity{}, err
	}
	return sl, sl.peer, nil
}

func (l *Listener) Addr() net.Addr { return l.pc.LocalAddr() }

func (l *Listener) Counters() Counters { return l.counters.snapshot() }

func (l *Listener) Sent() transport.SendStats { return l.meter.Stats() }

func (l *Listener) Rejected() []transport.PeerError {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.set.problems()
}

// Close leaves the dialers' links open: they carry on with a listener restarted on
// the same address. A Close that lost the race waits for the winner.
func (l *Listener) Close() error {
	l.closeOnce.Do(func() {
		l.accept.Close(nil)
		l.closeErr = l.pc.Close()
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, f := range l.flows {
			if f.link != nil {
				f.link.in.Close(nil)
				f.link = nil
			}
		}
	})
	return l.closeErr
}

func (l *Listener) watchPeers(changed <-chan struct{}) {
	for {
		select {
		case <-l.accept.Done():
			return
		case <-changed:
		}
		var links []transport.PeerLink
		links, changed = l.peers.Snapshot()
		l.reindex(links)
	}
}

func (l *Listener) reindex(links []transport.PeerLink) {
	now := l.t.now()
	set := indexPeers(links, epochOf(now))
	l.mu.Lock()
	defer l.mu.Unlock()
	l.table.follow(set, now)
	for key, f := range l.flows {
		if e := set.bySecret[key]; e != nil && e.link.Peer == f.entry.Load().link.Peer {
			f.entry.Store(e)
			continue
		}
		if f.link != nil {
			reason := transport.ErrRevoked
			if r, ok := set.refused[key]; ok && r.peer == f.entry.Load().link.Peer {
				reason = fmt.Errorf("%w: %w", transport.ErrSettingsRefused, r.err)
			}
			f.link.in.Close(reason)
		}
		delete(l.flows, key)
	}
	for key, e := range set.bySecret {
		if _, ok := l.flows[key]; ok {
			continue
		}
		f := &flow{}
		f.entry.Store(e)
		l.flows[key] = f
	}
	l.set = set
}

func (l *Listener) readLoop() {
	var b backoff
	for {
		ds, err := l.pc.ReadBatch()
		if err != nil {
			var netErr net.Error
			if !l.accept.Closed() && !errors.Is(err, net.ErrClosed) && errors.As(err, &netErr) {
				b.wait() // e.g. an ICMP error surfacing on the socket
				continue
			}
			// Closed, or a BatchConn that isn't a socket gave up (io.EOF).
			_ = l.Close()
			return
		}
		b.reset()
		for _, d := range ds {
			if !l.receive(d.B, d.From) {
				l.camo.Datagram(d.B, d.From)
			}
		}
	}
}

func (l *Listener) receive(d []byte, from net.Addr) bool {
	now := l.t.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.accept.Closed() {
		return false
	}
	e, o, v := l.admit(l.scratch[:0], l.set, l.table, d, now)
	if v < deliver {
		return false
	}
	if v == toAnswer {
		l.answer(e, d, o.sender, from, now)
		l.counters.received(0)
		return true
	}
	f := l.flows[string(e.link.Verifier)]
	if o.packets == 0 {
		// Cover keeps a link's address current, as data does, but carries
		// nothing to open one for.
		if f.link != nil && v == deliverNewest {
			f.link.remote.Store(&from)
		}
		l.counters.received(0)
		return true
	}
	if f.link == nil {
		// Only the current sender's newest counter opens a link: a reordered or
		// replayed datagram opens nothing toward the port it came from, while a
		// dialer whose link the app closed keeps sending newest counters and opens
		// one at once.
		if v != deliverNewest {
			l.counters.noLink.Add(1)
			return false
		}
		link := newServerLink(l, f, from)
		if !l.accept.TrySend(link) {
			return true // nobody is accepting: dropped, as the network would
		}
		f.link = link
	} else if v == deliverNewest {
		// Only the current sender's newest counter moves the link: an on-path
		// attacker can still race a datagram it holds ahead of the original, as
		// with WireGuard's own roaming.
		f.link.remote.Store(&from)
	}
	for packet, rest := nextFrame(o.frames); packet != nil; packet, rest = nextFrame(rest) {
		f.link.deliver(packet)
	}
	l.counters.received(o.packets)
	return true
}

type serverLink struct {
	l      *Listener
	flow   *flow
	peer   transport.Identity
	remote atomic.Pointer[net.Addr]
	in     *transport.Inbox[*[]byte] // of packetPool's
	writer
}

var packetPool = sync.Pool{New: func() any { return new([]byte) }}

func newServerLink(l *Listener, f *flow, from net.Addr) *serverLink {
	sl := &serverLink{
		l: l, flow: f, peer: f.entry.Load().link.Peer,
		in: transport.NewInbox[*[]byte](linkQueue),
	}
	sl.remote.Store(&from)
	sl.writer = writer{
		t: l.t, pc: l.pc, meter: &l.meter, sender: newSenderID(l.t.now()),
		seals: func() (cipher.AEAD, *rotatingID, transport.Padding) {
			e := f.entry.Load()
			return e.send, e.out, e.link.Shaping.Padding
		},
		to:     sl.RemoteAddr,
		closed: sl.in.Err,
	}
	return sl
}

// deliver copies the packet, which lives in the listener's scratch.
func (sl *serverLink) deliver(packet []byte) {
	bp := packetPool.Get().(*[]byte)
	*bp = append((*bp)[:0], packet...)
	if !sl.in.TrySend(bp) {
		packetPool.Put(bp)
	}
}

func (sl *serverLink) ReadPacket(p []byte) (int, error) {
	bp, err := sl.in.Recv(context.Background())
	if err != nil {
		return 0, err
	}
	defer packetPool.Put(bp)
	if len(*bp) > len(p) {
		return 0, io.ErrShortBuffer
	}
	return copy(p, *bp), nil
}

// Health: udp has no loss view, so no rule yet.
func (sl *serverLink) Health() transport.Report { return transport.Report{} }

func (sl *serverLink) Diag() map[string]string { return nil }

// Close closes this link only: the dialer's next newest counter opens a new
// one, a reordered or replayed datagram opens nothing.
func (sl *serverLink) Close() error {
	sl.l.mu.Lock()
	if sl.flow.link == sl {
		sl.flow.link = nil
	}
	sl.l.mu.Unlock()
	sl.in.Close(nil)
	return nil
}

func (sl *serverLink) LocalAddr() net.Addr  { return sl.l.pc.LocalAddr() }
func (sl *serverLink) RemoteAddr() net.Addr { return *sl.remote.Load() }
