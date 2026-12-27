package agent

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ifbind"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// p2pLinks is what the p2p transport (package p2p) asks of its data plane: the
// registry gets options, and the runner says what the map in use makes of them.
type p2pLinks struct {
	options p2p.Options
	// opened is nil where nothing but the transport itself keeps to what is allowed:
	// a worker, whose supervisor does, and a device but on macOS (deviceP2PLinks).
	opened *openedWays

	mu  sync.Mutex
	cur *p2pPlan // nil: stopped
}

type p2pPlan struct {
	space     transport.SpaceID
	section   netmap.Section
	observers []p2p.Observer
	transport *p2p.Transport
	linkUp    func(netmap.NodeID) bool
	ask       func(ctx context.Context, peer netip.Addr, r blobs.P2PRequest) ([]netip.AddrPort, error)
}

var errNoP2P = errors.New("agent: no p2p links here")

func newP2PLinks(log *slog.Logger) *p2pLinks {
	d := &p2pLinks{options: p2p.Options{Log: log}}
	d.options.Observers = func() []p2p.Observer {
		if p := d.plan(); p != nil {
			return p.observers
		}
		return nil
	}
	d.options.Ask = d.ask
	return d
}

// workerP2PLinks are a server's: what allow grants its supervisor enforces, and its
// router isn't asked for a port.
func workerP2PLinks(log *slog.Logger, allow func(ctx context.Context, from uint16, to []netip.AddrPort) (func(), error)) *p2pLinks {
	d := newP2PLinks(log)
	d.options.Listen = listenP2P(nil)
	d.options.Allow = allow
	return d
}

// deviceP2PLinks are bound to the physical network whatever the route scope, beside
// another VPN too. On Linux they carry the links' mark, by which the kill switch and
// the routes know them, and on Windows the kill switch knows the program; on macOS
// each address needs a route and a rule, which the runner puts in place (opened).
func deviceP2PLinks(log *slog.Logger, askRouter func() bool) *p2pLinks {
	d := newP2PLinks(log)
	d.options.Control = physicalControl
	d.options.Listen = listenP2P(physicalControl)
	d.options.Network = func() p2p.Network { return physicalNetwork(askRouter()) }
	o := &openedWays{grants: supervisor.NewGrants(time.Now()), changed: make(chan struct{}, 1), awaited: runtime.GOOS == "darwin"}
	d.options.Allow = func(ctx context.Context, from uint16, to []netip.AddrPort) (func(), error) {
		own, err := d.own()
		if err != nil {
			return nil, err
		}
		return o.allow(ctx, from, to, own)
	}
	d.opened = o
	return d
}

func listenP2P(control func(network, address string, c syscall.RawConn) error) func(context.Context) (*net.UDPConn, error) {
	return func(ctx context.Context) (*net.UDPConn, error) {
		c, err := (&net.ListenConfig{Control: control}).ListenPacket(ctx, "udp4", ":0")
		if err != nil {
			return nil, err
		}
		return c.(*net.UDPConn), nil
	}
}

func physicalControl(network, address string, c syscall.RawConn) error {
	if linksMarked {
		if err := routetable.SocketControl()(network, address, c); err != nil {
			return err
		}
	}
	return ifbind.Control(func(bool) (ifbind.Interface, error) {
		r, index, err := netcfg.PhysicalDefault(netcfg.IPv4)
		return ifbind.Interface{Name: r.Interface, Index: index}, err
	})(network, address, c)
}

func physicalNetwork(askRouter bool) (n p2p.Network) {
	r, index, err := netcfg.PhysicalDefault(netcfg.IPv4)
	if err != nil || !r.Gateway.IsValid() {
		return n
	}
	ifc, err := net.InterfaceByIndex(index)
	if err != nil {
		return n
	}
	addrs, _ := ifc.Addrs()
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Contains(r.Gateway) {
			n.Local = p.Addr()
		}
	}
	if askRouter {
		n.Gateway = r.Gateway
	}
	return n
}

func (d *p2pLinks) plan() *p2pPlan {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cur
}

// follow sets what the ways go by; nil engine: nothing opens until the next.
func (d *p2pLinks) follow(space netmap.SpaceID, s netmap.Section, reg *transport.Registry, engine *dataplane.Engine, b *blobs.Service) {
	if d == nil {
		return
	}
	var p *p2pPlan
	if t, ok := reg.Get(p2p.Name); ok && engine != nil && b != nil {
		p = &p2pPlan{space: transport.SpaceID(space), section: s, transport: t.(*p2p.Transport), linkUp: engine.LinkUp, ask: b.AskP2P, observers: observersOf(s, reg)}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cur = p
}

// observersOf are the servers' udp endpoints this node dials, without those by the exit
// interface: they'd see another address than the ways'.
func observersOf(s netmap.Section, reg *transport.Registry) (out []p2p.Observer) {
	for _, l := range dataplane.PathConfigFrom(s, reg, false).Table.Links {
		for _, e := range l.Endpoints {
			if e.Transport == udp.Name {
				out = append(out, p2p.Observer{Address: e.Address, Config: e.Config})
			}
		}
	}
	return out
}

func isP2P(e netmap.Endpoint) bool { return e.Transport == p2p.Name }

func hasP2P(l netmap.Link) bool { return slices.ContainsFunc(l.Endpoints, isP2P) }

// onlyP2P: the link may well never open, and its traffic has another path.
func onlyP2P(l netmap.Link) bool {
	return hasP2P(l) && !slices.ContainsFunc(l.Endpoints, func(e netmap.Endpoint) bool { return !isP2P(e) })
}

// answersP2P: a peer dials this node directly.
func answersP2P(s netmap.Section) bool {
	return slices.ContainsFunc(s.Inbound, func(in netmap.InboundLink) bool { return in.Transport == p2p.Name })
}

func onlyP2PPeers(links []netmap.Link) (out []path.NodeID) {
	for _, l := range links {
		if onlyP2P(l) {
			out = append(out, path.NodeID(l.Peer))
		}
	}
	return out
}

// changed is nil where the runner has nothing to put in place.
func (d *p2pLinks) changed() <-chan struct{} {
	if d == nil || d.opened == nil || !d.opened.awaited {
		return nil
	}
	return d.opened.changed
}

// scopedObservers need routes of their own only with RouteScopeOverlay, beside
// another VPN: with the other scope the links' endpoints have them.
func (d *p2pLinks) scopedObservers(scope routetable.RouteScope) (out []netip.Addr) {
	p := d.plan()
	if scope != routetable.RouteScopeOverlay || p == nil || !slices.ContainsFunc(p.section.Links, hasP2P) && !answersP2P(p.section) {
		return nil
	}
	for _, o := range p.observers {
		if a, err := netip.ParseAddrPort(o.Address); err == nil {
			out = append(out, a.Addr())
		}
	}
	return out
}

// own is what no learned address may be in: the space's network, and for a server those
// it is attached to. Two devices in one house meet in its network, so a device refuses
// only itself there, and the address that is everybody's.
func (d *p2pLinks) own() ([]netip.Prefix, error) {
	own, err := supervisor.AttachedNetworks()
	if d.opened != nil {
		own = selfAndBroadcast(own)
	}
	if p := d.plan(); err == nil && p != nil {
		own = append(own, p.section.Node.IPv4Network)
	}
	return own, err
}

// selfAndBroadcast takes each interface's address with its network.
func selfAndBroadcast(attached []netip.Prefix) (out []netip.Prefix) {
	for _, p := range attached {
		if !p.Addr().Is4() {
			continue
		}
		last := p.Addr().As4()
		binary.BigEndian.PutUint32(last[:], binary.BigEndian.Uint32(last[:])|uint32(1<<(32-p.Bits())-1))
		out = append(out, netip.PrefixFrom(p.Addr(), 32), netip.PrefixFrom(netip.AddrFrom4(last), 32))
	}
	return out
}

// usable are the peer's addresses this machine may learn. None is no error: the peer
// may still come by itself.
func (d *p2pLinks) usable(addrs []netip.AddrPort) ([]netip.AddrPort, error) {
	own, err := d.own()
	if err != nil {
		return nil, err
	}
	out, _ := supervisor.Learned(addrs, own)
	return out, nil
}

func (d *p2pLinks) ask(ctx context.Context, peer netip.Addr, r p2p.Request) (p2p.Answer, error) {
	p := d.plan()
	if p == nil || !p.reaches(peer) {
		return p2p.Answer{}, p2p.ErrNoTunnel
	}
	addrs, err := p.ask(ctx, peer, blobs.P2PRequest(r))
	if err != nil {
		return p2p.Answer{}, err
	}
	addrs, err = d.usable(addrs)
	return p2p.Answer{Addrs: addrs}, err
}

func (p *p2pPlan) reaches(peer netip.Addr) bool {
	for _, x := range p.section.Peers {
		if slices.Contains(x.Addresses, peer) {
			return slices.ContainsFunc(x.Paths, func(h netmap.Path) bool { return p.linkUp(h.FirstHop) })
		}
	}
	return false
}

// answer is for blobs.AnswerP2P.
func (d *p2pLinks) answer(ctx context.Context, from netmap.NodeID, r blobs.P2PRequest) ([]netip.AddrPort, error) {
	p := d.plan()
	if p == nil {
		return nil, errNoP2P
	}
	var err error
	if r.Addrs, err = d.usable(r.Addrs); err != nil {
		return nil, err
	}
	a, err := p.transport.Answer(ctx, transport.Identity{Space: p.space, Node: transport.NodeID(from)}, p2p.Request(r))
	return a.Addrs, err
}

// listener is the one that takes the peers' p2p links, if the map has any. Nothing
// in the map says where: each link has a socket of its own.
func (d *p2pLinks) listener(s netmap.Section, reg *transport.Registry) []Listener {
	t, ok := reg.Get(p2p.Name)
	if d == nil || !ok || !answersP2P(s) {
		return nil
	}
	return []Listener{{Key: p2p.Name, Transport: p2p.Name, Open: func(ctx context.Context, peers transport.Peers) (transport.Listener, error) {
		return t.Listen(ctx, transport.ListenConfig{}, transport.Admission{Peers: peers})
	}}}
}

// openedWays are what a device's p2p links may send to.
type openedWays struct {
	// changed is signalled for the runner, which puts them in place.
	changed chan struct{}
	awaited bool // allow waits for it

	mu      sync.Mutex
	last    uint64
	grants  *supervisor.Grants
	waiting []chan struct{}
}

func (o *openedWays) allow(ctx context.Context, from uint16, to []netip.AddrPort, own []netip.Prefix) (func(), error) {
	for _, a := range to {
		if err := supervisor.CheckLearned(a, own); err != nil {
			return nil, fmt.Errorf("agent: %w", err)
		}
	}
	done := make(chan struct{})
	o.mu.Lock()
	o.last++
	id := o.last
	err := o.grants.Take(time.Now(), id, from, to, own)
	if err == nil && o.awaited {
		o.waiting = append(o.waiting, done)
	}
	o.mu.Unlock()
	if err != nil {
		return nil, err
	}
	release := sync.OnceFunc(func() {
		o.mu.Lock()
		o.grants.Drop(id)
		o.mu.Unlock()
		o.signal()
	})
	if !o.awaited {
		return release, nil
	}
	o.signal()
	select {
	case <-done:
		return release, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}

func (o *openedWays) signal() {
	if !o.awaited {
		return
	}
	select {
	case o.changed <- struct{}{}:
	default:
	}
}

// now is what is open, sorted; placed is called once it is in place.
func (o *openedWays) now() (ways []firewall.LearnedWay, placed func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	waiting := o.waiting
	o.waiting = nil
	for _, d := range o.grants.Dials() {
		ways = append(ways, firewall.LearnedWay{From: d.From, To: d.Address})
	}
	return ways, func() {
		for _, w := range waiting {
			close(w)
		}
	}
}
