package p2p

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/redact"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

const (
	// punchFor outlasts what is left of the asking end's Dial.
	punchFor    = 10 * time.Second
	acceptQueue = 64
	// A peer's requests past maxRequests within requestsPer are refused: each makes
	// this machine send to addresses of the peer's choosing.
	maxRequests = 10
	requestsPer = 10 * time.Minute
	// keepEvery, up to half as much again, is less than routers remember a way for.
	keepEvery = 16 * time.Second
)

var (
	errNotListening = errors.New("p2p: not listening")
	errNoLink       = errors.New("p2p: the peer has no p2p link here")
	errTooOften     = errors.New("p2p: asked too often")
)

// listener accepts the links that requests led to.
type listener struct {
	t      *Transport
	peers  transport.Peers
	accept *transport.Inbox[accepted]

	mu    sync.Mutex
	links []transport.PeerLink
	of    map[transport.Identity]*asking
}

type accepted struct {
	transport.Link
	peer transport.Identity
}

// asking is a peer that has asked: it has one attempt and one link at a time.
type asking struct {
	turn sync.Mutex // one request after the other

	// Under the listener's mu.
	requests []time.Time // of the last requestsPer
	next     *inbound    // the last request's, until it has a link
	last     *inbound    // has a link or awaits it again, until next has one
	// was is a place's last way, for the node that its machine becomes.
	was remembered
}

func (a *asking) open() []*inbound {
	return slices.DeleteFunc([]*inbound{a.next, a.last}, func(in *inbound) bool { return in == nil })
}

// inbound is one request's socket with a udp listener on it, whose only peer is
// the one that asked, by the request's secret.
type inbound struct {
	s      *socket
	secret []byte
	table  *transport.PeerTable
	udp    transport.Listener // closing it closes s
	linked bool               // under the listener's mu
}

func (in *inbound) remember(far netip.AddrPort, gone time.Time) remembered {
	return remembered{Secret: in.secret, Port: in.s.port(), Far: far, Gone: gone}
}

// Listen needs no address: each link has a socket of its own.
func (t *Transport) Listen(_ context.Context, cfg transport.ListenConfig, admission transport.Admission) (transport.Listener, error) {
	if cfg.Address != "" {
		return nil, fmt.Errorf("p2p: listen address %q: want none", cfg.Address)
	}
	l := &listener{t: t, peers: admission.Peers, accept: transport.NewInbox[accepted](acceptQueue), of: map[transport.Identity]*asking{}}
	links, changed := l.peers.Snapshot()
	l.links = links
	for _, pl := range links {
		if r, ok := t.memory.taken(pl.Peer); ok {
			go l.resume(pl.Peer, r)
		}
	}
	go l.watchPeers(changed)
	t.listener.Store(l)
	return l, nil
}

func (l *listener) Accept(ctx context.Context) (transport.Link, transport.Identity, error) {
	a, err := l.accept.Recv(ctx)
	if err != nil {
		return nil, transport.Identity{}, err
	}
	return a.Link, a.peer, nil
}

func (l *listener) Addr() net.Addr { return &net.UDPAddr{IP: net.IPv4zero} }

func (l *listener) Close() error {
	l.t.listener.CompareAndSwap(l, nil)
	l.mu.Lock()
	l.accept.Close(nil)
	var open []*inbound
	for _, a := range l.of {
		open = append(open, a.open()...)
	}
	l.mu.Unlock()
	for _, in := range open {
		_ = in.udp.Close()
	}
	return nil
}

func (l *listener) watchPeers(changed <-chan struct{}) {
	for {
		select {
		case <-l.accept.Done():
			return
		case <-changed:
		}
		var links []transport.PeerLink
		links, changed = l.peers.Snapshot()
		var gone []*inbound
		l.mu.Lock()
		l.links = links
		for peer, a := range l.of {
			pl, ok := l.linkOf(peer)
			for _, in := range a.open() {
				in.table.Set(in.peers(pl, ok))
				if !ok && !in.linked {
					gone = append(gone, in)
				}
			}
		}
		l.mu.Unlock()
		for _, in := range gone {
			_ = in.udp.Close()
		}
		for _, pl := range links {
			l.handOver(pl.Peer)
		}
	}
}

// handOver has the last way of from's place, if there is one, go on as the node's, once
// the link there is closed and the node is in the table: from the same port, but by the
// node's own secret. Who else has the join link doesn't know that one. It takes the place of
// an earlier one that has no link: the machine asked again since.
func (l *listener) handOver(from transport.Identity) {
	place := from
	place.Place = true
	l.mu.Lock()
	pl, ok := l.linkOf(from)
	a := l.of[place]
	if from.Place || !ok || a == nil || a.was.Port == 0 {
		l.mu.Unlock()
		return
	}
	r := a.was
	a.was, r.Secret = remembered{}, pl.Verifier
	var unused *inbound
	if n := l.of[from]; n != nil && n.last != nil && !n.last.linked {
		unused, n.last = n.last, nil
	}
	l.mu.Unlock()
	if unused != nil {
		_ = unused.udp.Close()
	}
	go l.resume(from, r)
}

// linkOf needs l.mu held.
func (l *listener) linkOf(peer transport.Identity) (transport.PeerLink, bool) {
	i := slices.IndexFunc(l.links, func(pl transport.PeerLink) bool { return pl.Peer == peer })
	if i < 0 {
		return transport.PeerLink{}, false
	}
	return l.links[i], true
}

// peers is the table of the one peer: its link in the map, under the request's
// secret. Without one the udp listener ends the link as revoked.
func (in *inbound) peers(pl transport.PeerLink, ok bool) []transport.PeerLink {
	if !ok {
		return nil
	}
	return []transport.PeerLink{{Peer: pl.Peer, Verifier: in.secret, Shaping: pl.Shaping}}
}

// Answer is where the far end's Ask ends. It returns as this end starts to send.
func (t *Transport) Answer(ctx context.Context, from transport.Identity, r Request) (Answer, error) {
	l := t.listener.Load()
	if l == nil {
		return Answer{}, errNotListening
	}
	a, err := l.request(from)
	if err != nil {
		return Answer{}, err
	}
	a.turn.Lock()
	defer a.turn.Unlock()
	observing := t.newObserving()
	in, err := l.begin(ctx, a, from, r.Secret[:], 0, observing)
	if err != nil {
		return Answer{}, err
	}
	answer := Answer{Addrs: t.gather(ctx, in.s, observing)}
	to := offered(r.Addrs)
	if ok, err := in.s.admit(ctx, to); err != nil && !ok {
		_ = in.udp.Close()
		return Answer{}, fmt.Errorf("p2p: the peer's addresses: %w", err)
	}
	go l.punch(in, from, to)
	return answer, nil
}

func (l *listener) request(from transport.Identity) (*asking, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	pl, ok := l.linkOf(from)
	if !ok {
		return nil, errNoLink
	}
	if err := l.t.CheckInbound(pl); err != nil {
		return nil, err
	}
	a := l.of[from]
	if a == nil {
		a = &asking{}
		l.of[from] = a
	}
	a.requests = slices.DeleteFunc(a.requests, func(at time.Time) bool { return time.Since(at) >= requestsPer })
	if len(a.requests) >= maxRequests {
		return nil, errTooOften
	}
	a.requests = append(a.requests, time.Now())
	return a, nil
}

// begin replaces the peer's last attempt. On a port that isn't 0 the last way goes on,
// unless the peer has a newer one.
func (l *listener) begin(ctx context.Context, a *asking, from transport.Identity, secret []byte, port uint16, observing *observing) (*inbound, error) {
	l.mu.Lock()
	old := a.next
	l.mu.Unlock()
	if port == 0 && old != nil {
		_ = old.udp.Close()
	}
	s, err := l.t.newSocket(ctx, port)
	if err != nil {
		return nil, err
	}
	in := &inbound{s: s, secret: secret, table: transport.NewPeerTable()}
	admission := transport.Admission{Peers: in.table, Camouflage: observing}
	if port != 0 {
		//archcheck:ignore port-bound-outside-root p2p is made of udp links, by its design
		in.udp = l.t.udp.ListenOn(s, admission) // a packet from before the restart may be a replay
	} else if in.udp, err = l.t.udp.ListenForwarded(s, admission); err != nil {
		_ = s.Close()
		return nil, err
	}
	l.mu.Lock()
	pl, ok := l.linkOf(from)
	if ok = ok && !l.accept.Closed() && (port == 0 || a.last == nil); ok {
		in.table.Set(in.peers(pl, ok))
		if port == 0 {
			a.next = in
		} else {
			a.last = in
		}
	}
	l.mu.Unlock()
	if !ok {
		_ = in.udp.Close()
		return nil, errNoLink
	}
	s.onClose(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if a.next == in {
			a.next = nil
		}
		if a.last == in {
			a.last = nil
		}
	})
	return in, nil
}

// punch sends to the peer's addresses until its link's first packet, or gives up.
// Its questions, which find the way, the udp listener answers.
func (l *listener) punch(in *inbound, from transport.Identity, to []netip.AddrPort) {
	ctx, cancel := context.WithTimeout(in.s.ctx, punchFor)
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			for _, a := range to {
				_ = in.s.WriteBatch([][]byte{l.t.udp.Unasked(in.secret)}, net.UDPAddrFromAddrPort(a))
			}
			select {
			case <-ctx.Done():
			case <-time.After(often()):
			}
		}
	}()
	link, _, err := in.udp.Accept(ctx)
	if err != nil {
		l.t.o.Log.Info("no p2p link opened", "from", from, "err", redact.Error(err))
		_ = in.udp.Close()
		return
	}
	l.serve(in, from, link.(udpLink))
}

// serve passes on the peer's links, one after the other, until the socket closes or a
// day went by without one. In between, unless Options.Quiet, it sends to where the last one
// came from, now and then: so this end's router goes on letting it in.
func (l *listener) serve(in *inbound, from transport.Identity, link udpLink) {
	for {
		closed := make(chan struct{})
		l.mu.Lock()
		in.linked = true
		_, ok := l.linkOf(from)
		var old *inbound
		a := l.of[from]
		a.was = remembered{} // the way of an earlier link
		if a.next == in {
			old, a.last, a.next = a.last, in, nil
		}
		l.mu.Unlock()
		if old != nil {
			_ = old.udp.Close()
		}
		if !ok || !l.accept.TrySend(accepted{&inboundLink{udpLink: link, closed: closed}, from}) {
			_ = in.udp.Close()
			return
		}
		l.t.memory.setTaken(from, in.remember(addrPort(link.RemoteAddr()), time.Time{}))
		select {
		case <-closed:
		case <-in.s.ctx.Done():
			return
		}
		if from.Place {
			_ = in.udp.Close()
			l.mu.Lock()
			l.of[from].was = in.remember(addrPort(link.RemoteAddr()), time.Now())
			l.mu.Unlock()
			from.Place = false
			l.handOver(from)
			return
		}
		if l.t.memory.store == nil {
			_ = in.udp.Close()
			return
		}
		var err error
		if link, err = l.awaitAgain(in, from, in.remember(addrPort(link.RemoteAddr()), time.Now())); err != nil {
			return
		}
	}
}

// resume awaits, after a restart, the peer that r is of.
func (l *listener) resume(from transport.Identity, r remembered) {
	l.mu.Lock()
	a := l.of[from]
	if a == nil {
		a = &asking{}
		l.of[from] = a
	}
	l.mu.Unlock()
	a.turn.Lock()
	in, err := l.begin(context.Background(), a, from, r.Secret, r.Port, l.t.newObserving())
	a.turn.Unlock()
	if err != nil {
		l.t.o.Log.Debug("the last p2p link isn't kept open", "peer", from, "err", err)
		return
	}
	if ok, err := in.s.admit(in.s.ctx, []netip.AddrPort{r.Far}); !ok {
		l.t.o.Log.Debug("the last p2p link isn't kept open", "peer", from, "err", err)
		_ = in.udp.Close()
		return
	}
	if link, err := l.awaitAgain(in, from, r); err == nil {
		l.serve(in, from, link)
	}
}

func (l *listener) awaitAgain(in *inbound, from transport.Identity, r remembered) (udpLink, error) {
	if in.s.ctx.Err() != nil {
		return nil, net.ErrClosed // what replaced it may be remembered already
	}
	l.t.memory.setTaken(from, r)
	l.mu.Lock()
	in.linked = false
	_, ok := l.linkOf(from)
	l.mu.Unlock()
	if ok {
		ctx, cancel := context.WithTimeout(in.s.ctx, min(rememberFor, rememberFor-time.Since(r.Gone)))
		defer cancel()
		go l.keepOpen(ctx, in, r.Far)
		if link, _, err := in.udp.Accept(ctx); err == nil {
			return link.(udpLink), nil
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			l.t.memory.taken(from) // forgets it
		}
		l.mu.Lock()
		_, ok = l.linkOf(from)
		l.mu.Unlock()
	}
	_ = in.udp.Close()
	if !ok {
		l.t.memory.setTaken(from, remembered{})
	}
	return nil, errNoLink
}

func (l *listener) keepOpen(ctx context.Context, in *inbound, far netip.AddrPort) {
	for ctx.Err() == nil && !l.t.o.Quiet() {
		_ = in.s.WriteBatch([][]byte{l.t.udp.Unasked(in.secret)}, net.UDPAddrFromAddrPort(far))
		select {
		case <-ctx.Done():
		case <-time.After(keepEvery + rand.N(keepEvery/2)): //nolint:gosec // timing spread, not a secret
		}
	}
}

type udpLink interface {
	transport.Link
	transport.BatchWriter
}

// inboundLink says when it was closed.
type inboundLink struct {
	udpLink
	once   sync.Once
	closed chan struct{}
}

func (l *inboundLink) Close() error {
	defer l.once.Do(func() { close(l.closed) })
	return l.udpLink.Close()
}
