package dns

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/miekg/dns"
)

// Port is the port the resolver serves on and asks exit nodes' resolvers at.
const Port = 53

type RouteKind uint8

const (
	// RouteDirect asks the domestic upstream, around the tunnel.
	RouteDirect RouteKind = iota + 1
	// RouteTunnel asks the resolver at an exit node, through the tunnel.
	RouteTunnel
	// RouteBlock asks no one: the query fails.
	RouteBlock
)

type Route struct {
	Kind RouteKind
	// Via is the exit node's overlay address, for RouteTunnel.
	Via netip.Addr
	// ByName: a rule for the name itself decided.
	ByName bool
}

type Config struct {
	// Empty: the server doesn't listen.
	Listen []netip.Addr
	// Clients are the sources that may ask; anyone else is refused.
	Clients []netip.Prefix
	// Zones are the space's zones (netmap.Zones), lowercase without the
	// trailing dot; empty: no overlay names.
	Zones []string
	// Names are the overlay names in every zone, by label, and their addresses.
	Names map[string][]netip.Addr
	// Overlay are the space's overlay networks: their reverse names are
	// answered from Names, never forwarded.
	Overlay []netip.Prefix
	// Route decides where a name outside `.internal` is resolved (the name
	// lowercase, without the trailing dot). Nil: every name direct.
	Route func(name string) Route
	// RouteAddr decides where the reverse name (PTR) of an address outside
	// the overlay is resolved: where the address's packets go. Nil: direct.
	RouteAddr func(netip.Addr) Route
}

type Options struct {
	// Upstreams are tried in order, those that stayed silent last, until
	// SetUpstreams replaces them.
	Upstreams []netip.AddrPort
	// Control marks the direct upstream's sockets, as the links' are, so
	// they leave around the tunnel in route-table mode.
	Control func(network, address string, c syscall.RawConn) error
	// TunnelControl binds the sockets asking exit nodes to the overlay interface, so
	// those queries can leave through the tunnel only.
	TunnelControl func(network, address string, c syscall.RawConn) error
	// Net zero is the OS's sockets, with TunnelControl.
	Net Net
	// Sites, if set, has the addresses to answer for names whose Route is ByName, none being
	// that there is no way there. [Sites] is one.
	Sites interface {
		Address(name string, real netip.Addr) netip.Addr
	}
	// Port is the port to serve on; 0 is Port.
	Port uint16
	// TunnelPort is the port exit nodes' resolvers are asked at; 0 is Port.
	TunnelPort uint16
	// CacheSize bounds the cached answers; 0 is DefaultCacheSize, below
	// zero caches nothing.
	CacheSize int
	// Log gets failures to listen and a change of the first upstream, never
	// anything about a query.
	Log *slog.Logger
}

// Net has the sockets that clients ask at and exit nodes are asked from. A node brings those
// of a TCP/IP stack of its own where the OS's don't get to the overlay (Android keeps an
// app out of its own VPN).
type Net struct {
	ListenPacket func(at netip.AddrPort) (net.PacketConn, error)
	Listen       func(at netip.AddrPort) (net.Listener, error)
	Dial         func(ctx context.Context, network, address string) (net.Conn, error)
}

func osNet(control func(network, address string, c syscall.RawConn) error) Net {
	return Net{
		ListenPacket: func(at netip.AddrPort) (net.PacketConn, error) {
			return new(net.ListenConfig).ListenPacket(context.Background(), "udp", at.String())
		},
		Listen: func(at netip.AddrPort) (net.Listener, error) {
			return new(net.ListenConfig).Listen(context.Background(), "tcp", at.String())
		},
		Dial: dialWith(control),
	}
}

const DefaultCacheSize = 2048

const (
	upstreamTimeout = 2 * time.Second
	// An exit node gets the time to find two of its upstreams silent and ask a third.
	exitTimeout = 2*upstreamTimeout + time.Second
)

// Queries forwarded at once, in all and for one client; more are answered
// SERVFAIL.
const (
	maxInflight  = 256
	maxPerClient = 32
)

// Figures only, never a name.
type Counters struct {
	Queries   uint64
	Refused   uint64 // from a source that may not ask, or not a query
	Overlay   uint64 // answered from the overlay's names (or not found there)
	Direct    uint64 // for the direct upstream (cache hits included)
	Tunnel    uint64 // for an exit node, through the tunnel (cache hits included)
	Blocked   uint64
	CacheHits uint64
	Failed    uint64 // no upstream answered, or too many queries at once
}

type counters struct {
	queries, refused, overlay, direct, tunnel, blocked, cacheHits, failed atomic.Uint64
}

type Server struct {
	opts      Options
	upstreams atomic.Pointer[[]netip.AddrPort]
	cfg       atomic.Pointer[Config]
	cache     *cache
	inflight  chan struct{}
	n         counters
	recent    recentQueries
	exchange  exchangeFunc // exchangeWith, but in tests
	// ctx ends with Close, and the lookups under way with it.
	ctx    context.Context
	cancel context.CancelFunc

	clientsMu sync.Mutex
	perClient map[netip.Addr]int

	// mu is held while a listener waits for its queries to end: answering one never takes it.
	mu      sync.Mutex
	closed  bool
	serving map[netip.Addr]*listening
	retry   *time.Timer
	// failing are the addresses it couldn't listen on, said once each.
	failing map[netip.Addr]bool
}

type listening struct {
	udp, tcp *dns.Server
}

// New makes a server; it serves once Update gives it addresses.
func New(o Options) *Server {
	if o.Port == 0 {
		o.Port = Port
	}
	if o.TunnelPort == 0 {
		o.TunnelPort = Port
	}
	if o.CacheSize == 0 {
		o.CacheSize = DefaultCacheSize
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Net.Dial == nil {
		o.Net = osNet(o.TunnelControl)
	}
	s := &Server{opts: o, cache: newCache(max(o.CacheSize, 0)), inflight: make(chan struct{}, maxInflight), exchange: exchangeWith,
		perClient: map[netip.Addr]int{}, serving: map[netip.Addr]*listening{}, failing: map[netip.Addr]bool{}}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.cfg.Store(&Config{})
	s.SetUpstreams(o.Upstreams)
	return s
}

func (s *Server) SetUpstreams(u []netip.AddrPort) {
	u = slices.Clone(u)
	if old := s.upstreams.Swap(&u); old != nil && !slices.Equal(*old, u) {
		s.cache.flush()
	}
}

func (s *Server) HasUpstreams() bool {
	return len(*s.upstreams.Load()) > 0
}

// Unanswered: most of the queries sent to upstreams and exit nodes in the last
// minute got no answer.
func (s *Server) Unanswered() bool { return s.recent.mostUnanswered(time.Now()) }

func (s *Server) takeClient(src netip.Addr) bool {
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	if s.perClient[src] >= maxPerClient {
		return false
	}
	s.perClient[src]++
	return true
}

func (s *Server) releaseClient(src netip.Addr) {
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	if s.perClient[src]--; s.perClient[src] <= 0 {
		delete(s.perClient, src)
	}
}

// Update flushes the cache: its answers were cached under the old routes. An
// address it can't listen on yet is retried.
func (s *Server) Update(c Config) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.cfg.Store(&c)
	s.cache.flush()
	s.reconcile()
}

// s.mu is held.
func (s *Server) reconcile() {
	listen := s.cfg.Load().Listen
	want := make(map[netip.Addr]bool, len(listen))
	for _, a := range listen {
		want[a.Unmap()] = true
	}
	for a, l := range s.serving {
		if !want[a] {
			l.shutdown()
			delete(s.serving, a)
		}
	}
	failed := false
	for a := range want {
		if s.serving[a] != nil {
			continue
		}
		l, err := s.listen(a)
		if err != nil {
			if !s.failing[a] {
				s.opts.Log.Warn("DNS: can't listen yet, retrying", "address", a, "err", err)
				s.failing[a] = true
			}
			failed = true
			continue
		}
		delete(s.failing, a)
		s.serving[a] = l
	}
	if s.retry != nil {
		s.retry.Stop()
		s.retry = nil
	}
	if failed {
		s.retry = time.AfterFunc(time.Second, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if !s.closed {
				s.reconcile()
			}
		})
	}
}

func (s *Server) listen(a netip.Addr) (*listening, error) {
	at := netip.AddrPortFrom(a, s.opts.Port)
	pc, err := s.opts.Net.ListenPacket(at)
	if err != nil {
		return nil, err
	}
	ln, err := s.opts.Net.Listen(at)
	if err != nil {
		_ = pc.Close()
		return nil, err
	}
	h := dns.HandlerFunc(s.serveDNS)
	l := &listening{
		udp: &dns.Server{PacketConn: pc, Handler: h},
		tcp: &dns.Server{Listener: ln, Handler: h, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: func() time.Duration { return 10 * time.Second }},
	}
	// Shutdown refuses a server that hasn't started: wait for both.
	var started sync.WaitGroup
	for _, srv := range []*dns.Server{l.udp, l.tcp} {
		started.Add(1)
		var once sync.Once
		done := func() { once.Do(started.Done) }
		srv.NotifyStartedFunc = done
		go func() {
			_ = srv.ActivateAndServe()
			done()
		}()
	}
	started.Wait()
	return l, nil
}

func (l *listening) shutdown() {
	for _, srv := range []*dns.Server{l.udp, l.tcp} {
		_ = srv.Shutdown()
	}
}

func (s *Server) Counters() Counters {
	return Counters{
		Queries: s.n.queries.Load(), Refused: s.n.refused.Load(), Overlay: s.n.overlay.Load(),
		Direct: s.n.direct.Load(), Tunnel: s.n.tunnel.Load(), Blocked: s.n.blocked.Load(),
		CacheHits: s.n.cacheHits.Load(), Failed: s.n.failed.Load(),
	}
}

func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	s.cancel()
	if s.retry != nil {
		s.retry.Stop()
	}
	for a, l := range s.serving {
		l.shutdown()
		delete(s.serving, a)
	}
	s.cache.flush()
	return nil
}
