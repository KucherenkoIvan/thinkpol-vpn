package direct

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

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
)

var (
	errNotListening = errors.New("direct: not listening")
	errNoLink       = errors.New("direct: the peer has no direct link here")
	errTooOften     = errors.New("direct: asked too often")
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

// asking is a peer that has asked: it has one attempt or link at a time.
type asking struct {
	turn sync.Mutex // one request after the other

	// Under the listener's mu.
	requests []time.Time // of the last requestsPer
	cur      *inbound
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

// Listen needs no address: each link has a socket of its own.
func (t *Transport) Listen(_ context.Context, cfg transport.ListenConfig, admission transport.Admission) (transport.Listener, error) {
	if cfg.Address != "" {
		return nil, fmt.Errorf("direct: listen address %q: want none", cfg.Address)
	}
	l := &listener{t: t, peers: admission.Peers, accept: transport.NewInbox[accepted](acceptQueue), of: map[transport.Identity]*asking{}}
	links, changed := l.peers.Snapshot()
	l.links = links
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
		if a.cur != nil {
			open = append(open, a.cur)
		}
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
			if a.cur == nil {
				continue
			}
			pl, ok := l.linkOf(peer)
			a.cur.table.Set(a.cur.peers(pl, ok))
			if !ok && !a.cur.linked {
				gone = append(gone, a.cur)
			}
		}
		l.mu.Unlock()
		for _, in := range gone {
			_ = in.udp.Close()
		}
	}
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

// Answer is where the far end's Ask ends. It returns once this end is sending too.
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
	in, err := l.begin(ctx, a, from, r, observing)
	if err != nil {
		return Answer{}, err
	}
	answer := Answer{Addrs: t.gather(ctx, in.s, observing)}
	to := offered(r.Addrs)
	if ok, err := in.s.admit(ctx, to); err != nil && !ok {
		_ = in.udp.Close()
		return Answer{}, fmt.Errorf("direct: the peer's addresses: %w", err)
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

// begin replaces what the peer had.
func (l *listener) begin(ctx context.Context, a *asking, from transport.Identity, r Request, observing *observing) (*inbound, error) {
	l.mu.Lock()
	old := a.cur
	l.mu.Unlock()
	if old != nil {
		_ = old.udp.Close()
	}
	s, err := l.t.newSocket(ctx)
	if err != nil {
		return nil, err
	}
	in := &inbound{s: s, secret: r.Secret[:], table: transport.NewPeerTable()}
	if in.udp, err = l.t.udp.ListenForwarded(s, transport.Admission{Peers: in.table, Camouflage: observing}); err != nil {
		_ = s.Close()
		return nil, err
	}
	l.mu.Lock()
	pl, ok := l.linkOf(from)
	if ok = ok && !l.accept.Closed(); ok {
		in.table.Set(in.peers(pl, ok))
		a.cur = in
	}
	l.mu.Unlock()
	if !ok {
		_ = in.udp.Close()
		return nil, errNoLink
	}
	s.onClose(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if a.cur == in {
			a.cur = nil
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
		l.t.o.Log.Debug("no direct way opened", "peer", from, "err", err)
		_ = in.udp.Close()
		return
	}
	l.mu.Lock()
	in.linked = true
	_, ok := l.linkOf(from)
	l.mu.Unlock()
	if !ok || !l.accept.TrySend(accepted{&inboundLink{link.(udpLink), in.udp}, from}) {
		_ = in.udp.Close()
	}
}

type udpLink interface {
	transport.Link
	transport.BatchWriter
}

// inboundLink closes the attempt's socket with itself.
type inboundLink struct {
	udpLink
	l transport.Listener
}

func (l *inboundLink) Close() error {
	_ = l.udpLink.Close()
	return l.l.Close()
}
