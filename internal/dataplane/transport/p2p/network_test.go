package p2p

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
)

// world is networks behind NATs, in memory, for a synctest bubble.
type world struct {
	t     *testing.T
	delay time.Duration
	loss  float64
	first int // this many packets are lost before any arrives
	rng   *rand.Rand

	mu   sync.Mutex
	open int // sockets
	port uint16
}

// segment is one network; up is its way out, nil for the internet itself.
type segment struct {
	w     *world
	up    *nat
	hosts map[netip.AddrPort]*simConn
	nats  map[netip.Addr]*nat
}

type nat struct {
	inside, outside *segment
	addr            netip.Addr
	perDestination  bool // another outside port for every destination
	letsAllIn       bool // else only addresses and ports sent to
	// turnsAround: a packet from inside to an outside port goes back in, its sender
	// unchanged, while something went out by the port in the last 15 seconds.
	turnsAround bool
	used        map[uint16]time.Time
	ports       map[natKey]uint16
	in          map[uint16]netip.AddrPort
	sent        map[natKey]bool // outside port and destination
}

type natKey struct {
	from netip.AddrPort
	to   netip.AddrPort
}

func newWorld(t *testing.T) (*world, *segment) {
	w := &world{t: t, delay: 20 * time.Millisecond, rng: rand.New(rand.NewPCG(1, 2)), port: 40000}
	return w, w.segment(nil)
}

func (w *world) segment(up *nat) *segment {
	return &segment{w: w, up: up, hosts: map[netip.AddrPort]*simConn{}, nats: map[netip.Addr]*nat{}}
}

// behind is a new network behind a NAT with the outside address addr in s.
func (s *segment) behind(addr string) *segment {
	n := &nat{outside: s, addr: netip.MustParseAddr(addr), ports: map[natKey]uint16{}, in: map[uint16]netip.AddrPort{}, sent: map[natKey]bool{}, used: map[uint16]time.Time{}}
	n.inside = s.w.segment(n)
	s.nats[n.addr] = n
	return n.inside
}

// route needs w.mu held.
func (s *segment) route(from, to netip.AddrPort, d []byte) {
	if c := s.hosts[to]; c != nil {
		time.AfterFunc(s.w.delay, func() { c.receive(from, d) })
		return
	}
	if n := s.nats[to.Addr()]; n != nil {
		inner, ok := n.in[to.Port()]
		if ok && (n.letsAllIn || n.sent[natKey{to, from}]) {
			n.inside.route(from, inner, d)
		}
		return
	}
	if s.up == nil {
		return
	}
	if to.Addr() != s.up.addr {
		s.up.outside.route(s.up.translate(from, to), to, d)
	} else if s.up.turnsAround && time.Since(s.up.used[to.Port()]) < 15*time.Second {
		s.route(from, s.up.in[to.Port()], d)
	}
}

func (n *nat) translate(from, to netip.AddrPort) netip.AddrPort {
	key := natKey{from: from}
	if n.perDestination {
		key.to = to
	}
	p, ok := n.ports[key]
	if !ok {
		n.outside.w.port++
		p = n.outside.w.port
		n.ports[key], n.in[p] = p, from
	}
	n.used[p] = time.Now()
	out := netip.AddrPortFrom(n.addr, p)
	n.sent[natKey{out, to}] = true
	return out
}

type simConn struct {
	s      *segment
	addr   netip.AddrPort
	may    func(to netip.AddrPort) bool // nil: anywhere
	queue  chan transport.Datagram
	closed chan struct{}
	once   sync.Once
}

func (s *segment) listen(ip string, may func(netip.AddrPort) bool) *simConn {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	s.w.open++
	s.w.port++
	c := &simConn{
		s: s, may: may, addr: netip.AddrPortFrom(netip.MustParseAddr(ip), s.w.port),
		queue: make(chan transport.Datagram, 1024), closed: make(chan struct{}),
	}
	s.hosts[c.addr] = c
	return c
}

func (c *simConn) receive(from netip.AddrPort, d []byte) {
	select {
	case <-c.closed:
	case c.queue <- transport.Datagram{B: d, From: net.UDPAddrFromAddrPort(from)}:
	default:
	}
}

func (c *simConn) ReadBatch() ([]transport.Datagram, error) {
	select {
	case <-c.closed:
		return nil, net.ErrClosed
	case d := <-c.queue:
		return []transport.Datagram{d}, nil
	}
}

func (c *simConn) WriteBatch(ds [][]byte, to net.Addr) error {
	a := addrPort(to)
	if c.may != nil && !c.may(a) {
		select {
		case <-c.closed: // before what was allowed is released
			return net.ErrClosed
		default:
		}
		c.s.w.t.Errorf("a packet to %v, which wasn't allowed", a)
	}
	c.s.w.mu.Lock()
	defer c.s.w.mu.Unlock()
	for _, d := range ds {
		if c.s.w.first > 0 {
			c.s.w.first--
		} else if c.s.w.rng.Float64() >= c.s.w.loss {
			c.s.route(c.addr, a, bytes.Clone(d))
		}
	}
	return nil
}

func (c *simConn) LocalAddr() net.Addr { return net.UDPAddrFromAddrPort(c.addr) }

func (c *simConn) Close() error {
	c.once.Do(func() {
		close(c.closed)
		c.s.w.mu.Lock()
		defer c.s.w.mu.Unlock()
		c.s.w.open--
		delete(c.s.hosts, c.addr)
	})
	return nil
}

// server answers how it sees a socket; its links are udp's.
type server struct {
	at    netip.AddrPort
	table *transport.PeerTable
}

func newServer(t *testing.T, internet *segment) *server {
	c := internet.listen("192.0.2.1", nil)
	sv := &server{at: c.addr, table: transport.NewPeerTable()}
	l, err := udp.New(udp.Options{}).ListenForwarded(c, transport.Admission{Peers: sv.table})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return sv
}

// end is one machine.
type end struct {
	*Transport
	w     *world
	id    transport.Identity
	peers *transport.PeerTable

	mu      sync.Mutex
	server  *server
	allowed map[netip.AddrPort]int
	grants  int // not released
	refuse  bool
	refused netip.Addr    // nothing is allowed to it
	slow    time.Duration // Allow
	conns   []*simConn
	network Network
	far     *end // whom Ask reaches; nil: no tunnel
	asked   int
}

func newEnd(t *testing.T, s *segment, ip string, sv *server) *end {
	e := &end{w: s.w, id: transporttest.RandomIdentity(), peers: transport.NewPeerTable(), server: sv, allowed: map[netip.AddrPort]int{}}
	e.network.Local = netip.MustParseAddr(ip)
	var observers []Observer
	if sv != nil {
		p := transporttest.SymmetricPeer()
		links, _ := sv.table.Snapshot()
		sv.table.Set(append(links[:len(links):len(links)], p.PeerLink))
		synctest.Wait()
		observers = []Observer{{Address: sv.at.String(), Config: transport.DialConfig{Credential: p.Credential}}}
	}
	e.Transport = New(Options{
		Observers: func() []Observer { return observers },
		Network: func() Network {
			e.mu.Lock()
			defer e.mu.Unlock()
			return e.network
		},
		Allow: e.allow,
		Ask: func(ctx context.Context, _ netip.Addr, r Request) (Answer, error) {
			e.mu.Lock()
			far := e.far
			e.asked++
			e.mu.Unlock()
			if far == nil {
				return Answer{}, ErrNoTunnel
			}
			return far.Answer(ctx, e.id, r)
		},
	})
	e.open = func(context.Context) (transport.BatchConn, error) {
		c := s.listen(ip, e.may)
		e.mu.Lock()
		e.conns = append(e.conns, c)
		e.mu.Unlock()
		return c, nil
	}
	return e
}

// opensAPort has the router of e's network open e's port.
func (e *end) opensAPort(lan *segment, sv *server) {
	e.mapPort = func(_ context.Context, s *socket, _ Network) netip.AddrPort {
		e.w.mu.Lock()
		defer e.w.mu.Unlock()
		return lan.up.translate(addrPort(s.LocalAddr()), sv.at)
	}
}

func (e *end) may(to netip.AddrPort) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.allowed[to] > 0 || e.server != nil && to == e.server.at
}

func (e *end) allow(_ context.Context, from uint16, to []netip.AddrPort) (func(), error) {
	bubble.Sleep(e.slow)
	e.mu.Lock()
	defer e.mu.Unlock()
	if from != e.conns[len(e.conns)-1].addr.Port() {
		e.w.t.Errorf("allowed for port %d, not the socket's", from)
	}
	if e.refuse || slices.ContainsFunc(to, func(a netip.AddrPort) bool { return a.Addr() == e.refused }) {
		return nil, fmt.Errorf("refused")
	}
	for _, a := range to {
		e.allowed[a]++
	}
	e.grants++
	return sync.OnceFunc(func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		for _, a := range to {
			e.allowed[a]--
		}
		e.grants--
	}), nil
}

// nothingLeft: no socket but the servers', no grant.
func (w *world) nothingLeft(servers int, ends ...*end) {
	w.t.Helper()
	synctest.Wait()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.open != servers {
		w.t.Errorf("%d sockets still open", w.open-servers)
	}
	for _, e := range ends {
		e.mu.Lock()
		if e.grants != 0 {
			w.t.Errorf("%d grants not released", e.grants)
		}
		e.mu.Unlock()
	}
}
