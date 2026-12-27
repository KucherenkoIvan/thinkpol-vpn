package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/learned"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ifbind"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/meeting"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/meeting/nostr"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct/stun"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct/tunnel"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct/udpask"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct/upnp"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// directWays binds the direct transport (package direct) to its data plane: the
// adapters of its ports and their order. The runner says what the map in use makes of
// them.
type directWays struct {
	transport *direct.Transport
	options   direct.Options // the transport's
	meeting   *meeting.Meeting
	// dial reaches the relays by the physical network.
	dial func(ctx context.Context, network, address string) (net.Conn, error)
	// opened is nil where nothing but the transport itself keeps to what is allowed:
	// a worker, whose supervisor does, and a device but on macOS (deviceDirectWays).
	opened *openedWays

	mu  sync.Mutex
	cur *directPlan // nil: stopped
}

type directPlan struct {
	space   transport.SpaceID
	section netmap.Section
	servers []path.Endpoint
	outside netmap.Outside
	tunnel  tunnel.Paths
	// handshakes are the peers' last.
	handshakes func() map[netmap.NodeID]time.Time
}

var errNoDirectWays = errors.New("agent: no direct ways here")

type socketControl = func(network, address string, c syscall.RawConn) error

// newDirectWays completes o with what all have alike.
func newDirectWays(own netmap.WireGuardPrivateKey, control socketControl, o direct.Options) *directWays {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	d := &directWays{dial: (&net.Dialer{Control: control}).DialContext}
	d.meeting = meeting.New(own, d.meetingPlan, d.answer, o.Log)
	if o.Listen == nil {
		o.Listen = func(ctx context.Context, port uint16) (transport.BatchConn, error) {
			c, err := listenUDP(ctx, control, port)
			if err != nil {
				return nil, err
			}
			return transport.NewBatchConn(c), nil
		}
	}
	o.Observers = d.observers
	o.Tunnel = usableOnly{tunnel.New(d.paths), d}
	o.Others = []direct.Courier{usableOnly{d.meeting, d}}
	d.options, d.transport = o, direct.New(o)
	return d
}

// workerDirectWays are a server's: what s.AllowDirect grants its supervisor enforces,
// and its router isn't asked for a port.
func workerDirectWays(own netmap.WireGuardPrivateKey, log *slog.Logger, s worker.Session) *directWays {
	o := direct.Options{Log: log, Allow: s.AllowDirect}
	if s.Kept != nil {
		o.Memory = s.Kept
	}
	return newDirectWays(own, nil, o)
}

// deviceDirectWays are bound to the physical network whatever the route scope, beside
// another VPN too. On Linux they carry the links' mark, by which the kill switch and
// the routes know them, and on Windows the kill switch knows the program; on macOS
// each address needs a route and a rule, which the runner puts in place (opened).
func deviceDirectWays(own netmap.WireGuardPrivateKey, log *slog.Logger, askRouter func() bool, m direct.Memory) *directWays {
	opened := &openedWays{grants: learned.NewGrants(time.Now()), changed: make(chan struct{}, 1), awaited: runtime.GOOS == "darwin"}
	var d *directWays
	d = newDirectWays(own, physicalControl, direct.Options{
		Log: log, Memory: m,
		Network: func() direct.Network { return physicalNetwork(askRouter()) },
		Router: upnp.New(func(ctx context.Context) (*net.UDPConn, error) { return listenUDP(ctx, physicalControl, 0) },
			physicalControl, log),
		Allow: func(ctx context.Context, from uint16, to []netip.AddrPort) (func(), error) {
			own, err := d.own()
			if err != nil {
				return nil, err
			}
			return opened.allow(ctx, from, to, own)
		},
	})
	d.opened = opened
	return d
}

func listenUDP(ctx context.Context, control socketControl, port uint16) (*net.UDPConn, error) {
	c, err := (&net.ListenConfig{Control: control}).ListenPacket(ctx, "udp4", fmt.Sprintf(":%d", port))
	if err != nil {
		return nil, err
	}
	return c.(*net.UDPConn), nil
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

func physicalNetwork(askRouter bool) (n direct.Network) {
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

func (d *directWays) plan() *directPlan {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cur
}

// follow sets what the ways go by; nil engine: nothing opens until the next.
func (d *directWays) follow(space netmap.SpaceID, s netmap.Section, reg *transport.Registry, engine *dataplane.Engine, b *blobs.Service) {
	if d == nil {
		return
	}
	var p *directPlan
	if _, ok := reg.Get(direct.Name); ok && engine != nil && b != nil {
		p = &directPlan{
			space: transport.SpaceID(space), section: s, servers: serversOf(s, reg), outside: outsideOf(s),
			tunnel: tunnel.Paths{Peers: s.Peers, LinkUp: engine.LinkUp, Ask: b.AskDirect},
			handshakes: func() map[netmap.NodeID]time.Time {
				last := map[netmap.NodeID]time.Time{}
				for _, p := range engine.Status().Peers {
					last[p.ID] = p.LastHandshake
				}
				return last
			},
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cur = p
}

// serversOf are the endpoints this node dials, without those by the exit interface:
// they'd see another address than the ways'.
func serversOf(s netmap.Section, reg *transport.Registry) (out []path.Endpoint) {
	for _, l := range dataplane.PathConfigFrom(s, reg, false).Table.Links {
		out = append(out, l.Endpoints...)
	}
	return out
}

// outsideOf is who outside the space this node may turn to: nobody without a direct
// link, and nobody at an address that a link dials by the exit interface, where all
// packets go that way.
func outsideOf(s netmap.Section) (o netmap.Outside) {
	if !slices.ContainsFunc(s.Links, hasDirect) && !slices.ContainsFunc(s.Inbound, isDirectInbound) {
		return o
	}
	byExit := func(a netip.AddrPort) bool {
		return slices.ContainsFunc(s.Links, func(l netmap.Link) bool {
			return slices.ContainsFunc(l.Endpoints, func(e netmap.Endpoint) bool { return e.ByExitInterface && e.Address == a })
		})
	}
	o.STUN = slices.DeleteFunc(slices.Clone(s.Outside.STUN), byExit)
	o.Relays = slices.DeleteFunc(slices.Clone(s.Outside.Relays), func(r netmap.NostrRelay) bool { return byExit(r.Address) })
	return o
}

// observers are the space's servers, and only where none of them answers those outside
// the space.
func (d *directWays) observers() [][]direct.Observer {
	p := d.plan()
	if p == nil {
		return nil
	}
	var public []direct.Observer
	for _, a := range p.outside.STUN {
		public = append(public, stun.New(a))
	}
	return [][]direct.Observer{p.own(), public}
}

func (p *directPlan) own() (out []direct.Observer) {
	for _, e := range p.servers {
		if o, ok := udpask.Of(e.Transport, e.Address, e.Config); ok {
			out = append(out, o)
		}
	}
	return out
}

func (d *directWays) paths() *tunnel.Paths {
	if p := d.plan(); p != nil {
		return &p.tunnel
	}
	return nil
}

func (d *directWays) meetingPlan() meeting.Plan {
	p := d.plan()
	if p == nil {
		return meeting.Plan{}
	}
	return meeting.Plan{Boards: d.boards(p.outside.Relays), Peers: p.peers(func(id netmap.NodeID) bool {
		return slices.ContainsFunc(p.section.Links, func(l netmap.Link) bool { return l.Peer == id && hasDirect(l) })
	})}
}

func (d *directWays) boards(relays []netmap.NostrRelay) (out []meeting.Board) {
	for _, r := range relays {
		out = append(out, nostr.Relay{URL: r.URL, Address: r.Address, Dial: d.dial})
	}
	return out
}

func (p *directPlan) peers(which func(netmap.NodeID) bool) (out []meeting.Peer) {
	for _, x := range p.section.Peers {
		if which(x.ID) {
			out = append(out, meeting.Peer{ID: x.ID, Key: x.WireGuardKey, Addresses: x.Addresses})
		}
	}
	return out
}

const (
	missingEvery = 5 * time.Second
	// missingFor is how long a server goes on listening once nobody is missing.
	missingFor = time.Minute
	// sessionFor is how long WireGuard uses a handshake's keys: a peer that talks has a
	// later one.
	sessionFor = 180 * time.Second
)

// missing is whether a machine with a direct link to this one may be cut off. One that is
// connected through other servers and silent counts too: nothing tells it from one that
// is gone.
func (p *directPlan) missing(now time.Time) bool {
	var last map[netmap.NodeID]time.Time
	return slices.ContainsFunc(p.section.Peers, func(x netmap.Peer) bool {
		if !p.links(x.ID) || p.tunnel.LinkUp(x.ID) {
			return false
		}
		if last == nil {
			last = p.handshakes()
		}
		return !p.tunnel.Up(x) || now.Sub(last[x.ID]) > sessionFor
	})
}

// links is whether id opens a direct link to this node.
func (p *directPlan) links(id netmap.NodeID) bool {
	return slices.ContainsFunc(p.section.Inbound, func(in netmap.InboundLink) bool { return in.Peer == id && isDirectInbound(in) })
}

// listenWhileMissing listens at the meeting place, until ctx ends, while a machine with
// a direct link to this one is missing: for all of them, so that who reads along doesn't
// learn which.
func (d *directWays) listenWhileMissing(ctx context.Context) {
	type place struct {
		relays []netmap.NostrRelay
		peers  []meeting.Peer
	}
	var at place
	leave := func() {}
	defer func() { leave() }()
	tick := time.NewTicker(missingEvery)
	defer tick.Stop()
	var missed time.Time
	for {
		var now time.Time
		select {
		case <-ctx.Done():
			return
		case now = <-tick.C:
		}
		var want place
		if p := d.plan(); p != nil && len(p.outside.Relays) > 0 {
			if p.missing(now) {
				missed = now
			}
			if !missed.IsZero() && now.Sub(missed) < missingFor {
				want = place{p.outside.Relays, p.peers(p.links)}
			}
		}
		if reflect.DeepEqual(want, at) {
			continue
		}
		leave()
		at = want
		lctx, cancel := context.WithCancel(ctx)
		leave = cancel
		if len(at.peers) > 0 {
			go d.meeting.Listen(lctx, meeting.Plan{Boards: d.boards(at.relays), Peers: at.peers})
		}
	}
}

func isDirectInbound(in netmap.InboundLink) bool { return in.Transport == direct.Name }

func isDirect(e netmap.Endpoint) bool { return e.Transport == direct.Name }

func hasDirect(l netmap.Link) bool { return slices.ContainsFunc(l.Endpoints, isDirect) }

// onlyDirect: the link may well never open, and its traffic has another path.
func onlyDirect(l netmap.Link) bool {
	return hasDirect(l) && !slices.ContainsFunc(l.Endpoints, func(e netmap.Endpoint) bool { return !isDirect(e) })
}

func onlyDirectPeers(links []netmap.Link) (out []path.NodeID) {
	for _, l := range links {
		if onlyDirect(l) {
			out = append(out, path.NodeID(l.Peer))
		}
	}
	return out
}

// changed is nil where the runner has nothing to put in place.
func (d *directWays) changed() <-chan struct{} {
	if d == nil || d.opened == nil || !d.opened.awaited {
		return nil
	}
	return d.opened.changed
}

// scopedObservers need routes of their own only with RouteScopeOverlay, beside
// another VPN: with the other scope the links' endpoints have them.
func (d *directWays) scopedObservers(scope routetable.RouteScope) (out []netip.Addr) {
	p := d.plan()
	if scope != routetable.RouteScopeOverlay || p == nil || !slices.ContainsFunc(p.section.Links, hasDirect) {
		return nil
	}
	for _, o := range p.own() {
		out = append(out, o.At().Addr())
	}
	return out
}

// outsideWays are to those outside the space.
func (d *directWays) outsideWays() (out []firewall.LearnedWay) {
	p := d.plan()
	if p == nil {
		return nil
	}
	for _, a := range p.outside.STUN {
		out = append(out, firewall.LearnedWay{To: a})
	}
	for _, r := range p.outside.Relays {
		if w := (firewall.LearnedWay{TCP: true, To: r.Address}); !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

func (d *directWays) own() ([]netip.Prefix, error) {
	own, err := learned.Attached()
	if p := d.plan(); err == nil && p != nil {
		own = append(own, p.section.Node.IPv4Network)
	}
	return own, err
}

// usable are the peer's addresses this machine may learn. None is no error: the peer
// may still come by itself.
func (d *directWays) usable(addrs []netip.AddrPort) ([]netip.AddrPort, error) {
	own, err := d.own()
	if err != nil {
		return nil, err
	}
	out, _ := learned.Usable(addrs, own)
	return out, nil
}

// usableOnly leaves out of the far end's answer what this machine may not learn.
type usableOnly struct {
	direct.Courier
	d *directWays
}

func (u usableOnly) Ask(ctx context.Context, peer netip.Addr, r direct.Request) (direct.Answer, error) {
	a, err := u.Courier.Ask(ctx, peer, r)
	if err != nil {
		return direct.Answer{}, err
	}
	a.Addrs, err = u.d.usable(a.Addrs)
	return a, err
}

// answer is blobs.Options' AnswerDirect, and the meeting place's.
func (d *directWays) answer(ctx context.Context, from netmap.NodeID, r direct.Request) (direct.Answer, error) {
	p := d.plan()
	if p == nil {
		return direct.Answer{}, errNoDirectWays
	}
	var err error
	if r.Addrs, err = d.usable(r.Addrs); err != nil {
		return direct.Answer{}, err
	}
	return d.transport.Answer(ctx, transport.Identity{Space: p.space, Node: transport.NodeID(from)}, r)
}

// listener is the one that takes the peers' direct links, if the map has any. Nothing
// in the map says where: each link has a socket of its own.
func (d *directWays) listener(s netmap.Section, reg *transport.Registry) []Listener {
	_, ok := reg.Get(direct.Name)
	if d == nil || !ok || !slices.ContainsFunc(s.Inbound, isDirectInbound) {
		return nil
	}
	return []Listener{{Key: direct.Name, Transport: direct.Name, Open: func(ctx context.Context, peers transport.Peers) (transport.Listener, error) {
		return d.transport.Listen(ctx, transport.ListenConfig{}, transport.Admission{Peers: peers})
	}}}
}

// openedWays are what a device's direct ways may send to.
type openedWays struct {
	// changed is signalled for the runner, which puts them in place.
	changed chan struct{}
	awaited bool // allow waits for it

	mu      sync.Mutex
	last    uint64
	grants  *learned.Grants
	waiting []chan struct{}
}

func (o *openedWays) allow(ctx context.Context, from uint16, to []netip.AddrPort, own []netip.Prefix) (func(), error) {
	for _, a := range to {
		if err := learned.Check(a, own); err != nil {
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
	for _, w := range o.grants.Ways() {
		ways = append(ways, firewall.LearnedWay{From: w.From, To: w.To})
	}
	return ways, func() {
		for _, w := range waiting {
			close(w)
		}
	}
}
