// Package memory is an in-process transport: links between listeners and
// dialers of one Network, with no sockets. A network behaves like a datagram
// transport or like a stream transport (Semantics), so the layers above can
// be tested against both; either way it passes the conformance suite and
// nothing answers a bad credential. It refuses any shaping.
//
// Datagram: packets are dropped when a reader falls behind, a redial with
// the same credential replaces the old link at the listener, and closing one
// end leaves the other open. Stream: writes block until the reader takes
// the packet (backpressure), nothing is lost or reordered, closing either
// end closes both, and a credential keeps its two newest links, as
// reality's listener does (a redial supersedes the one before the last);
// Latency puts a wire between the ends. With both, closing a listener
// closes the dialers' ends too: there is no wire for a restarted
// listener to pick them up from.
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

// Name is the transport's name in a registry.
const Name = "memory"

// Semantics is how a network's links behave.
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

// Addr is an address on a Network.
type Addr string

func (Addr) Network() string  { return "memory" }
func (a Addr) String() string { return string(a) }

// Network is a set of endpoints, and the transport.Transport that reaches
// them.
type Network struct {
	sem       Semantics
	shaping   transport.ShapingSupport
	mu        sync.Mutex
	listeners map[string]*Listener
	dials     atomic.Uint64
	latency   time.Duration
}

var _ transport.Transport = (*Network)(nil)

// Option configures a Network.
type Option func(*Network)

// AcceptShaping makes a network accept any valid shaping instead of
// refusing it, so maps whose links are shaped can be tested in-process.
// There is no wire, so accepted shaping changes nothing and Overhead stays
// 0.
func AcceptShaping() Option {
	return func(n *Network) { n.shaping = transport.AllShaping }
}

// Latency makes a stream network's links carry every packet, and a
// close, d on its way, as a wire would: what an end wrote before it
// closed still reaches the other, which closes after it, and what was on
// its way to an end that closed is lost. A datagram network ignores it.
func Latency(d time.Duration) Option {
	return func(n *Network) { n.latency = d }
}

// NewNetwork returns an empty network whose links behave as sem says.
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

// Configure implements transport.Transport: memory has no options.
func (n *Network) Configure(options json.RawMessage) error {
	return transport.DecodeOptions(options, &struct{}{})
}

// Network implements transport.Transport: memory links stand in for
// datagrams on the wire.
func (n *Network) Network() string { return "udp" }

var errEmpty = errors.New("memory: empty credential")

// checkShaping refuses shaping unless the network was made with
// AcceptShaping: there is no wire to shape, so by default memory refuses
// rather than pretend.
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

// Listen implements transport.Transport: cfg.Address is any free name.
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

// Dial implements transport.Dialer. With a credential the listener doesn't
// accept, it returns a link whose packets go to the listener's camouflage.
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

// Listener is a memory transport listener. The accept inbox is its
// lifecycle: it closes first, so a closing listener never hands out a
// link from Accept.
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
	// Ends closed from the dialer's side go.
	l.live = slices.DeleteFunc(l.live, func(le liveEnd) bool { return le.e.in.Closed() })
	l.live = append(l.live, liveEnd{server, pl})
	l.mu.Unlock()
	if sem == Stream && l.net.latency > 0 {
		client.startWire(l.net.latency)
		server.startWire(l.net.latency)
	}

	select {
	case <-l.accept.Done():
	case <-ctx.Done():
		_ = server.Close()
		return nil, ctx.Err()
	case l.accept.Queue() <- server:
		// The older links go only once the newer one is in; a stream
		// network keeps the newest of them too.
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
	_ = server.Close()
	return nil, fmt.Errorf("memory: dial %s: %w", l.addr, transport.ClosedError(nil))
}

// lookup finds the peer link for cred and whether CheckInbound refuses
// it; ok is false when the table has none.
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

// Accept implements transport.Listener.
func (l *Listener) Accept(ctx context.Context) (transport.Link, transport.Identity, error) {
	e, err := l.accept.Recv(ctx)
	if err != nil {
		return nil, transport.Identity{}, err
	}
	return e, e.peer, nil
}

// Addr implements transport.Listener.
func (l *Listener) Addr() net.Addr { return l.addr }

// Close implements transport.Listener and frees the endpoint. The accept
// inbox closes first, so Accept hands out no link of a closing listener,
// and a Close that lost the race waits for the winner.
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

// end is one end of a memory link.
type end struct {
	sem           Semantics
	local, remote Addr
	peer          transport.Identity
	other         *end         // nil for a dialer the listener didn't accept
	camo          func([]byte) // where such a dialer's packets go
	onClose       func()
	latency       time.Duration
	wire          chan wired // to other, with Latency; nil without

	in *transport.Inbox[[]byte]
}

// liveEnd is an accepted end and the peer link it was accepted for.
type liveEnd struct {
	e  *end
	pl transport.PeerLink
}

// wired is a packet, or a close, on its way to the other end.
type wired struct {
	p       []byte
	due     time.Time
	closing bool
}

// startWire makes e's packets and close reach the other end d after they
// were written.
func (e *end) startWire(d time.Duration) {
	e.latency, e.wire = d, make(chan wired, linkQueue)
	go e.carry()
}

// carry delivers what is on e's wire when it is due, until it delivers
// the close or the other end closes.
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
			// A close read before the data it follows would drop it.
			for drain := time.Now().Add(time.Second); e.other.in.Len() > 0 && time.Now().Before(drain); {
				select {
				case <-gone:
					return
				case <-time.After(time.Millisecond):
				}
			}
			e.other.shut(nil)
			return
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

// ReadPacket implements transport.Link: the packets the other end wrote.
func (e *end) ReadPacket(p []byte) (int, error) {
	return transport.ReadPacketFrom(e.in, p)
}

// Health implements transport.Link: memory links judge nothing.
func (e *end) Health() transport.Report { return transport.Report{} }

// Diag implements transport.Link: none.
func (e *end) Diag() map[string]string { return nil }

// WritePacket implements transport.Link.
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
	case e.wire != nil:
		select {
		case e.wire <- wired{p: c, due: time.Now().Add(e.latency)}:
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
	// Only the first closer propagates: the other end's shut comes back
	// here, and its Inbox turns the second Close away.
	if !e.in.Close(reason) || e.sem != Stream || e.other == nil {
		return
	}
	if e.wire == nil {
		e.other.shut(nil)
		return
	}
	// The close follows what was written before it, without blocking a
	// closer that holds the listener's lock.
	w := wired{due: time.Now().Add(e.latency), closing: true}
	go func() {
		select {
		case e.wire <- w:
		case <-e.other.in.Done():
		}
	}()
}

func (e *end) LocalAddr() net.Addr  { return e.local }
func (e *end) RemoteAddr() net.Addr { return e.remote }
