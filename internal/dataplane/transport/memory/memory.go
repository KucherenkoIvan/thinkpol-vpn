// Package memory is an in-process transport: links between listeners and
// dialers of one Network, with no sockets, behaving like a datagram or a stream
// transport (Semantics) so the layers above can be tested against both.
//
// Datagram: packets are dropped when a reader falls behind, a redial with the
// same credential replaces the old link, and closing one end leaves the other
// open. Stream: writes block until the reader takes the packet, closing either
// end closes both, and a credential keeps its two newest links, as reality's
// listener does. With both, closing a listener closes the dialers' ends too: there
// is no wire for a restarted listener to pick them up from.
package memory

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

const (
	acceptQueue = 64
	linkQueue   = 1024
)

const Name = "memory"

type Semantics int

const (
	Datagram Semantics = iota
	Stream
)

func (s Semantics) String() string {
	if s == Stream {
		return "stream"
	}
	return "datagram"
}

type Addr string

func (Addr) Network() string  { return "memory" }
func (a Addr) String() string { return string(a) }

type Network struct {
	sem       Semantics
	shaping   transport.ShapingSupport
	mu        sync.Mutex
	listeners map[string]*Listener
	dials     atomic.Uint64
	latency   func() time.Duration // nil: none
}

var _ transport.Transport = (*Network)(nil)

type Option func(*Network)

// AcceptShaping makes a network accept any valid shaping, so maps whose links are
// shaped can be tested in-process. It changes nothing: there is no wire.
func AcceptShaping() Option {
	return func(n *Network) { n.shaping = transport.AllShaping }
}

// Latency makes links carry every packet, and a stream's close, d on its way:
// what an end wrote before it closed still reaches the other, and what was on
// its way to an end that closed is lost.
func Latency(d time.Duration) Option {
	return VaryingLatency(func() time.Duration { return d })
}

// VaryingLatency is Latency with a d for each packet. A packet never overtakes
// the one before it.
func VaryingLatency(d func() time.Duration) Option {
	return func(n *Network) { n.latency = d }
}

func NewNetwork(sem Semantics, opts ...Option) *Network {
	n := &Network{sem: sem, listeners: make(map[string]*Listener)}
	for _, o := range opts {
		o(n)
	}
	return n
}

func (n *Network) Name() string                   { return Name }
func (n *Network) Dialer() transport.Dialer       { return n }
func (n *Network) Overhead(transport.Shaping) int { return 0 }
func (n *Network) DefaultTiming() transport.Timing {
	return transport.Timing{IdleCheckMin: 5 * time.Second, IdleCheckMax: 14 * time.Second}
}

func (n *Network) Configure(options json.RawMessage) error {
	return transport.DecodeOptions(options, &struct{}{})
}

// Network: memory links stand in for datagrams on the wire.
func (n *Network) Network() string { return "udp" }

var errEmpty = errors.New("memory: empty credential")

// There is no wire to shape, so by default memory refuses rather than pretend.
func (n *Network) checkShaping(s transport.Shaping) error {
	if err := n.shaping.Check(s); err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	return nil
}

func (n *Network) CheckEndpoint(endpoint string, cfg transport.DialConfig) error {
	if endpoint == "" {
		return errors.New("memory: empty endpoint")
	}
	if len(cfg.Credential) == 0 {
		return errEmpty
	}
	return n.checkShaping(cfg.Shaping)
}

func (n *Network) CheckInbound(pl transport.PeerLink) error {
	if len(pl.Verifier) == 0 {
		return errEmpty
	}
	return n.checkShaping(pl.Shaping)
}

// Listen takes any free name as cfg.Address.
func (n *Network) Listen(_ context.Context, cfg transport.ListenConfig, admission transport.Admission) (transport.Listener, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, taken := n.listeners[cfg.Address]; taken {
		return nil, fmt.Errorf("memory: %s already in use", cfg.Address)
	}
	l := &Listener{
		net: n, addr: Addr(cfg.Address), peers: admission.Peers, camo: transport.OrDrop(admission.Camouflage),
		accept: transport.NewInbox[*end](acceptQueue),
	}
	links, changed := admission.Peers.Snapshot()
	l.links = links
	n.listeners[cfg.Address] = l
	go l.watchPeers(changed)
	return l, nil
}

// Dial with a credential the listener doesn't accept returns a link whose
// packets go to the listener's camouflage.
func (n *Network) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("memory: dial %s: %w", endpoint, err)
	}
	if err := n.CheckEndpoint(endpoint, cfg); err != nil {
		return nil, err
	}
	n.mu.Lock()
	l := n.listeners[endpoint]
	n.mu.Unlock()
	if l == nil {
		return nil, fmt.Errorf("memory: dial %s: connection refused", endpoint)
	}
	local := Addr(fmt.Sprintf("dialer-%d", n.dials.Add(1)))
	return l.connect(ctx, local, cfg.Credential)
}

// Listener's accept inbox is its lifecycle: it closes first, so a closing
// listener never hands out a link from Accept.
type Listener struct {
	net   *Network
	addr  Addr
	peers transport.Peers
	camo  transport.Camouflage

	accept *transport.Inbox[*end]

	mu    sync.Mutex
	links []transport.PeerLink
	live  []liveEnd // accepted, open server ends, oldest first

	closeOnce sync.Once
}

func (l *Listener) connect(ctx context.Context, local Addr, cred []byte) (transport.Link, error) {
	sem := l.net.sem
	client := newEnd(sem, local, l.addr)
	server := newEnd(sem, l.addr, local)
	l.mu.Lock()
	if l.accept.Closed() {
		l.mu.Unlock()
		return nil, fmt.Errorf("memory: dial %s: %w", l.addr, transport.ClosedError(nil))
	}
	// Looked up and registered under one lock, so a table change either
	// sees the new end or happened before the lookup.
	pl, refused, ok := l.net.lookup(l.links, cred)
	if !ok || refused != nil {
		l.mu.Unlock()
		client.camo = func(p []byte) { l.camo.Datagram(p, local) }
		return client, nil
	}
	server.peer = pl.Peer
	client.other, server.other = server, client
	server.onClose = func() {
		l.mu.Lock()
		l.live = slices.DeleteFunc(l.live, func(le liveEnd) bool { return le.e == server })
		l.mu.Unlock()
	}
	l.live = slices.DeleteFunc(l.live, func(le liveEnd) bool { return le.e.in.Closed() })
	l.live = append(l.live, liveEnd{server, pl})
	l.mu.Unlock()
	if l.net.latency != nil {
		client.startWire(l.net.latency)
		server.startWire(l.net.latency)
	}

	select {
	case <-l.accept.Done():
	case <-ctx.Done():
		_, _ = server.Close(), client.Close()
		return nil, ctx.Err()
	case l.accept.Queue() <- server:
		// The older links go only once the newer one is in; a stream network
		// keeps the newest of them too.
		l.mu.Lock()
		keep := 1
		if l.net.sem == Stream {
			keep = 2
		}
		var superseded []*end
		for i := len(l.live) - 1; i >= 0; i-- {
			if !same(l.live[i].pl, pl) {
				continue
			}
			if keep > 0 {
				keep--
				continue
			}
			superseded = append(superseded, l.live[i].e)
		}
		l.live = slices.DeleteFunc(l.live, func(le liveEnd) bool { return slices.Contains(superseded, le.e) })
		for _, e := range superseded {
			e.shut(transport.ErrSuperseded)
		}
		l.mu.Unlock()
		if !l.accept.Closed() {
			return client, nil
		}
	}
	_, _ = server.Close(), client.Close()
	return nil, fmt.Errorf("memory: dial %s: %w", l.addr, transport.ClosedError(nil))
}

func (n *Network) lookup(links []transport.PeerLink, cred []byte) (pl transport.PeerLink, refused error, ok bool) {
	for _, pl := range links {
		if len(pl.Verifier) > 0 && subtle.ConstantTimeCompare(pl.Verifier, cred) == 1 {
			return pl, n.CheckInbound(pl), true
		}
	}
	return transport.PeerLink{}, nil, false
}

func same(a, b transport.PeerLink) bool {
	return a.Peer == b.Peer && bytes.Equal(a.Verifier, b.Verifier)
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
		l.mu.Lock()
		l.links = links
		kept := l.live[:0]
		for _, le := range l.live {
			cur, refused, ok := l.net.lookup(links, le.pl.Verifier)
			switch {
			case ok && same(cur, le.pl) && refused == nil:
				le.pl = cur // same credential: new settings apply
				kept = append(kept, le)
				continue
			case ok && same(cur, le.pl):
				le.e.shut(fmt.Errorf("%w: %w", transport.ErrSettingsRefused, refused))
			default:
				le.e.shut(transport.ErrRevoked)
			}
		}
		clear(l.live[len(kept):])
		l.live = kept
		l.mu.Unlock()
	}
}

func (l *Listener) Accept(ctx context.Context) (transport.Link, transport.Identity, error) {
	e, err := l.accept.Recv(ctx)
	if err != nil {
		return nil, transport.Identity{}, err
	}
	return e, e.peer, nil
}

func (l *Listener) Addr() net.Addr { return l.addr }

// Close frees the endpoint. One that lost the race waits for the winner.
func (l *Listener) Close() error {
	l.closeOnce.Do(func() {
		l.accept.Close(nil)
		l.mu.Lock()
		for _, le := range l.live {
			le.e.shut(nil)
			le.e.other.shut(nil)
		}
		l.live = nil
		l.mu.Unlock()
		l.net.mu.Lock()
		delete(l.net.listeners, string(l.addr))
		l.net.mu.Unlock()
	})
	return nil
}

type end struct {
	sem           Semantics
	local, remote Addr
	peer          transport.Identity
	other         *end         // nil for a dialer the listener didn't accept
	camo          func([]byte) // where such a dialer's packets go
	onClose       func()
	latency       func() time.Duration
	wire          chan wired // to other, with Latency; nil without

	in *transport.Inbox[[]byte]
}

type liveEnd struct {
	e  *end
	pl transport.PeerLink
}

type wired struct {
	p       []byte
	due     time.Time
	closing bool
}

func (e *end) startWire(d func() time.Duration) {
	e.latency, e.wire = d, make(chan wired, linkQueue)
	go e.carry()
}

func (e *end) carry() {
	gone := e.other.in.Done()
	for {
		var w wired
		select {
		case w = <-e.wire:
		case <-gone:
			return
		}
		if d := time.Until(w.due); d > 0 {
			t := time.NewTimer(d)
			select {
			case <-t.C:
			case <-gone:
				t.Stop()
				return
			}
		}
		if w.closing {
			// A close read before the data it follows would drop it, the packet
			// a reader has taken and not yet returned included: hence a wait
			// after the queue is empty too.
			drain := time.Now().Add(time.Second)
			for empty := false; !empty && time.Now().Before(drain); {
				empty = e.other.in.Len() == 0
				select {
				case <-gone:
					return
				case <-time.After(time.Millisecond):
				}
			}
			e.other.shut(nil)
			return
		}
		if e.sem == Datagram {
			e.other.in.TrySend(w.p)
			continue
		}
		select {
		case e.other.in.Queue() <- w.p:
		case <-gone:
			return
		}
	}
}

func newEnd(sem Semantics, local, remote Addr) *end {
	return &end{sem: sem, local: local, remote: remote, in: transport.NewInbox[[]byte](linkQueue)}
}

func (e *end) ReadPacket(p []byte) (int, error) {
	return transport.ReadPacketFrom(e.in, p)
}

func (e *end) Health() transport.Report { return transport.Report{} }

func (e *end) Diag() map[string]string { return nil }

func (e *end) WritePacket(p []byte) error {
	if err := transport.CheckPacketSize(p); err != nil {
		return err
	}
	if err := e.in.Err(); err != nil {
		return err
	}
	c := append([]byte(nil), p...)
	switch {
	case e.other == nil:
		e.camo(c)
	case e.wire != nil && e.sem == Datagram:
		select {
		case e.wire <- wired{p: c, due: time.Now().Add(e.latency())}:
		default: // more on its way than a reader may fall behind: drop
		}
	case e.wire != nil:
		select {
		case e.wire <- wired{p: c, due: time.Now().Add(e.latency())}:
		case <-e.in.Done():
			return e.in.Err()
		}
	case e.sem == Stream:
		select {
		case e.other.in.Queue() <- c:
		case <-e.other.in.Done(): // closing one end closes both
			e.shut(nil)
			return e.in.Err()
		case <-e.in.Done():
			return e.in.Err()
		}
	default:
		e.other.in.TrySend(c) // reader too slow: drop, as the network would
	}
	return nil
}

func (e *end) Close() error {
	if e.onClose != nil {
		e.onClose()
	}
	e.shut(nil)
	return nil
}

func (e *end) shut(reason error) {
	// Only the first closer propagates: the other end's shut comes back here,
	// and its Inbox turns the second Close away.
	if !e.in.Close(reason) || e.sem != Stream || e.other == nil {
		return
	}
	if e.wire == nil {
		e.other.shut(nil)
		return
	}
	// Don't block a closer that holds the listener's lock.
	w := wired{due: time.Now().Add(e.latency()), closing: true}
	go func() {
		select {
		case e.wire <- w:
		case <-e.other.in.Done():
		}
	}()
}

func (e *end) LocalAddr() net.Addr  { return e.local }
func (e *end) RemoteAddr() net.Addr { return e.remote }
