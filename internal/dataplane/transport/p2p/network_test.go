package p2p

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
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
	sent        map[natKey]time.Time // when last, by outside port and destination
}

// natForgets is how long after a packet out its answers are let in.
const natForgets = 30 * time.Second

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
	n := &nat{outside: s, addr: netip.MustParseAddr(addr), ports: map[natKey]uint16{}, in: map[uint16]netip.AddrPort{}, sent: map[natKey]time.Time{}, used: map[uint16]time.Time{}}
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
		if ok && (n.letsAllIn || time.Since(n.sent[natKey{to, from}]) < natForgets) {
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
	n.sent[natKey{out, to}] = time.Now()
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
	s.w.port++
	port := s.w.port
	s.w.mu.Unlock()
	return s.listenAt(ip, port, may)
}

func (s *segment) listenAt(ip string, port uint16, may func(netip.AddrPort) bool) *simConn {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	s.w.open++
	c := &simConn{
		s: s, may: may, addr: netip.AddrPortFrom(netip.MustParseAddr(ip), port),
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

// server says how it sees who asks.
type server struct {
	*simConn
	asked atomic.Int32
}

func newServer(t *testing.T, internet *segment) *server {
	sv := &server{simConn: internet.listen("192.0.2.1", nil)}
	t.Cleanup(func() { _ = sv.Close() })
	go func() {
		for {
			ds, err := sv.ReadBatch()
			if err != nil {
				return
			}
			for _, d := range ds {
				sv.asked.Add(1)
				_ = sv.WriteBatch([][]byte{append(d.B, addrPort(d.From).String()...)}, d.From)
			}
		}
	}()
	return sv
}

// question is an Observer at a server.
type question struct {
	at netip.AddrPort
	id string
}

func ask(sv *server) Observer { return question{sv.addr, cryptorand.Text()} }

func (q question) At() netip.AddrPort { return q.at }
func (q question) Question() []byte   { return []byte(q.id) }

func (q question) Answer(d []byte) (netip.AddrPort, bool) {
	s, ok := strings.CutPrefix(string(d), q.id)
	if !ok {
		return netip.AddrPort{}, false
	}
	return netip.MustParseAddrPort(s), true
}

// end is one node.
type end struct {
	*Transport
	w     *world
	id    transport.Identity
	peers *transport.PeerTable

	mu      sync.Mutex
	allowed map[netip.AddrPort]int
	grants  int // not released
	refuse  bool
	refused netip.Addr    // nothing is allowed to it
	slow    time.Duration // Allow
	conns   []*simConn
	network Network
	far     *end // whom the tunnel reaches; nil: no tunnel
	asked   int
}

// tunnel is an end's courier.
type tunnel struct{ *end }

func (e tunnel) Ready(netip.Addr) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.far != nil
}

func (e tunnel) Ask(ctx context.Context, _ netip.Addr, r Request) (Answer, error) {
	e.mu.Lock()
	far := e.far
	e.asked++
	e.mu.Unlock()
	return far.Answer(ctx, e.id, r)
}

func newEnd(t *testing.T, s *segment, ip string, sv *server) *end {
	e := &end{w: s.w, id: transporttest.RandomIdentity(), peers: transport.NewPeerTable(), allowed: map[netip.AddrPort]int{}}
	e.network.Local = netip.MustParseAddr(ip)
	observers := func() [][]Observer { return nil }
	if sv != nil {
		observers = func() [][]Observer { return [][]Observer{{ask(sv)}} }
	}
	e.Transport = New(Options{
		Listen: func(_ context.Context, port uint16) (transport.BatchConn, error) {
			var c *simConn
			if port == 0 {
				c = s.listen(ip, e.may)
			} else {
				c = s.listenAt(ip, port, e.may)
			}
			e.mu.Lock()
			e.conns = append(e.conns, c)
			e.mu.Unlock()
			return c, nil
		},
		Observers: observers,
		Network: func() Network {
			e.mu.Lock()
			defer e.mu.Unlock()
			return e.network
		},
		Allow:  e.allow,
		Tunnel: tunnel{e},
	})
	return e
}

// opensAPort has the router of e's network open e's port.
func (e *end) opensAPort(lan *segment, sv *server) {
	e.o.Router = routerFunc(func(port uint16) netip.AddrPort {
		e.w.mu.Lock()
		defer e.w.mu.Unlock()
		return lan.up.translate(netip.AddrPortFrom(e.network.Local, port), sv.addr)
	})
}

func (e *end) may(to netip.AddrPort) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, g := range e.o.Observers() {
		if slices.ContainsFunc(g, func(o Observer) bool { return o.At() == to }) {
			return true
		}
	}
	return e.allowed[to] > 0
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

// courierFunc is always ready.
type courierFunc func(ctx context.Context, r Request) (Answer, error)

func (f courierFunc) Ready(netip.Addr) bool { return true }

func (f courierFunc) Ask(ctx context.Context, _ netip.Addr, r Request) (Answer, error) {
	return f(ctx, r)
}

type routerFunc func(port uint16) netip.AddrPort

func (f routerFunc) Open(_, _ context.Context, _ Network, port uint16) netip.AddrPort { return f(port) }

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
