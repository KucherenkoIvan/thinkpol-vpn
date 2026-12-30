package engine

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/learned"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/meeting"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p/stun"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p/tunnel"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p/udpask"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p/upnp"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// P2P binds the p2p transport (package p2p) to its data plane: the
// adapters of its ports and their order. The plane says what the map in use makes of
// them.
type P2P struct {
	transport *p2p.Transport
	options   p2p.Options // the transport's
	meeting   *meeting.Meeting
	board     func(netmap.NostrRelay) meeting.Board
	// opened is a device's (NewDeviceP2P); a worker's is nil, since its supervisor
	// keeps to what is allowed.
	opened   *openedWays
	attached func() ([]netip.Prefix, error)

	mu  sync.Mutex
	cur *p2pPlan // nil: stopped
	// deaf ends listenWhileMissing, nil while it doesn't run.
	deaf func()
	// applied is signalled once the map in use is another.
	applied chan struct{}
}

type p2pPlan struct {
	space   transport.SpaceID
	section netmap.Section
	servers []path.Endpoint
	outside netmap.Outside
	tunnel  tunnel.Paths
	// handshakes are the peers' last.
	handshakes func() map[netmap.NodeID]time.Time
	// places are the open ones.
	places func() []netmap.Place
	// awaits: others have to find this node at any time.
	awaits bool
}

var (
	errNoP2P  = errors.New("agent: no p2p links here")
	errLinked = errors.New("agent: the peer has a link here already")
)

// NewBoard is a relay as a board where notes are left, which dial reaches by the physical
// network.
type NewBoard func(r netmap.NostrRelay, dial func(ctx context.Context, network, address string) (net.Conn, error)) meeting.Board

type socketControl = func(network, address string, c syscall.RawConn) error

// newP2P completes o with what all have alike.
func newP2P(own netmap.WireGuardPrivateKey, control socketControl, board NewBoard, o p2p.Options) *P2P {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	d := &P2P{applied: make(chan struct{}, 1), attached: learned.Attached, board: func(r netmap.NostrRelay) meeting.Board { return board(r, (&net.Dialer{Control: control}).DialContext) }}
	d.meeting = meeting.New(own, d.meetingPlan, d.answerNote, o.Log)
	if o.Listen == nil {
		o.Listen = func(ctx context.Context, port uint16) (transport.BatchConn, error) {
			c, err := listenUDP(ctx, control, port)
			if err != nil {
				return nil, err
			}
			return transport.NewBatchConn(c), nil
		}
	}
	o.Quiet = func() bool { p := d.plan(); return p == nil || !p.awaits }
	byTunnel := tunnel.New(d.paths)
	o.Observers = d.observers
	o.Tunnel = d.usableOnly(byTunnel.Ready, byTunnel.Ask)
	o.TunnelMayCome = d.tunnelMayCome
	o.Others = []p2p.Courier{d.usableOnly(d.meeting.Ready, d.meeting.Ask)}
	d.options, d.transport = o, p2p.New(o)
	return d
}

// NewWorkerP2P is a server's: what allow grants its supervisor enforces, and its router
// isn't asked for a port. m may be nil.
func NewWorkerP2P(own netmap.WireGuardPrivateKey, log *slog.Logger, board NewBoard, allow Allow, m p2p.Memory) *P2P {
	return newP2P(own, nil, board, p2p.Options{Log: log, Allow: allow, Memory: m})
}

// Allow is [p2p.Options.Allow].
type Allow = func(ctx context.Context, from uint16, to []netip.AddrPort) (release func(), err error)

// DeviceWays is how a device's p2p links leave: by the physical network, as its other
// links do.
type DeviceWays struct {
	Control func(network, address string, c syscall.RawConn) error
	// Physical is this machine's address on the physical network, and its gateway's; zero
	// without one.
	Physical func() (local, gateway netip.Addr)
	// Awaited: each address needs a rule of the kill switch, on a Mac a route too, before a
	// socket may send to it, which the plane puts in place (opened). Elsewhere the kill switch and
	// the routes know the socket itself.
	Awaited bool
	// Attached is learned.Attached, but where the OS doesn't let this process ask (Android).
	Attached func() ([]netip.Prefix, error)
}

func NewDeviceP2P(own netmap.WireGuardPrivateKey, log *slog.Logger, board NewBoard, w DeviceWays, askRouter func() bool, m p2p.Memory) *P2P {
	opened := &openedWays{grants: learned.NewGrants(time.Now()), changed: make(chan struct{}, 1), awaited: w.Awaited}
	var d *P2P
	d = newP2P(own, w.Control, board, p2p.Options{
		Log: log, Memory: m,
		Network: func() p2p.Network {
			local, gateway := w.Physical()
			if !askRouter() {
				gateway = netip.Addr{}
			}
			return p2p.Network{Local: local, Gateway: gateway}
		},
		Router: upnp.New(func(ctx context.Context) (*net.UDPConn, error) { return listenUDP(ctx, w.Control, 0) }, w.Control, log),
		Allow: func(ctx context.Context, from uint16, to []netip.AddrPort) (func(), error) {
			return d.Allow(ctx, from, to)
		},
	})
	d.opened, d.attached = opened, w.Attached
	return d
}

// Allow is a device's [p2p.Options.Allow].
func (d *P2P) Allow(ctx context.Context, from uint16, to []netip.AddrPort) (func(), error) {
	own, err := d.own()
	if err != nil {
		return nil, err
	}
	return d.opened.allow(ctx, from, to, own)
}

func listenUDP(ctx context.Context, control socketControl, port uint16) (*net.UDPConn, error) {
	c, err := (&net.ListenConfig{Control: control}).ListenPacket(ctx, "udp4", fmt.Sprintf(":%d", port))
	if err != nil {
		return nil, err
	}
	return c.(*net.UDPConn), nil
}

// Transport is nil without p2p links.
func (d *P2P) Transport() *p2p.Transport {
	if d == nil {
		return nil
	}
	return d.transport
}

func (d *P2P) plan() *p2pPlan {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cur
}

// follow sets what the ways go by; nil engine: nothing opens until the next.
func (d *P2P) follow(space netmap.SpaceID, s netmap.Section, reg *transport.Registry, engine *dataplane.Engine, b *blobs.Service) {
	if d == nil {
		return
	}
	var p *p2pPlan
	if _, ok := reg.Get(p2p.Name); ok && engine != nil && b != nil {
		p = &p2pPlan{
			space: transport.SpaceID(space), section: s, servers: serversOf(s, reg), outside: domain.OutsideOf(s),
			tunnel: tunnel.Paths{Peers: s.Peers, LinkUp: engine.LinkUp, Ask: func(ctx context.Context, peer netip.Addr, r p2p.Request) (p2p.Answer, error) {
				addrs, err := b.AskP2P(ctx, peer, blobs.P2PRequest(r))
				return p2p.Answer{Addrs: addrs}, err
			}},
			handshakes: func() map[netmap.NodeID]time.Time {
				last := map[netmap.NodeID]time.Time{}
				for _, p := range engine.Status().Peers {
					last[p.ID] = p.LastHandshake
				}
				return last
			},
			places: engine.OpenPlaces,
			awaits: d.opened == nil || s.Node.Ingress, // else it may be a phone
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cur = p
	switch awaits := p != nil && p.awaits; {
	case awaits && d.deaf == nil:
		ctx, cancel := context.WithCancel(context.Background())
		d.deaf = cancel
		go d.listenWhileMissing(ctx)
	case !awaits && d.deaf != nil:
		d.deaf()
		d.deaf = nil
	}
}

// mapApplied has the node listen at once for whom the map brought: a machine may ask within
// seconds.
func (d *P2P) mapApplied() {
	if d == nil {
		return
	}
	select {
	case d.applied <- struct{}{}:
	default:
	}
}

// followOnly has the ways open only what s has, on a machine without a map.
func (d *P2P) followOnly(space netmap.SpaceID, s netmap.Section) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cur = &p2pPlan{space: transport.SpaceID(space), section: s, outside: domain.OutsideOf(s)}
}

// serversOf are the endpoints this node dials, without those by the egress interface:
// they'd see another address than the ways'.
func serversOf(s netmap.Section, reg *transport.Registry) (out []path.Endpoint) {
	for _, l := range dataplane.PathConfigFrom(s, reg, false).Table.Links {
		out = append(out, l.Endpoints...)
	}
	return out
}

// observers are the space's servers, then the STUN servers, for where none of the first
// sees this node's public address.
func (d *P2P) observers() [][]p2p.Observer {
	p := d.plan()
	if p == nil {
		return nil
	}
	var public []p2p.Observer
	for _, a := range p.outside.STUN {
		public = append(public, stun.New(a))
	}
	return [][]p2p.Observer{p.own(), public}
}

func (p *p2pPlan) own() (out []p2p.Observer) {
	for _, e := range p.servers {
		if o, ok := udpask.Of(e.Transport, e.Address, e.Config); ok {
			out = append(out, o)
		}
	}
	return out
}

func (d *P2P) paths() *tunnel.Paths {
	if p := d.plan(); p != nil {
		return &p.tunnel
	}
	return nil
}

// tunnelMayCome is whether the map has a path to peer through another node.
func (d *P2P) tunnelMayCome(peer netip.Addr) bool {
	p := d.plan()
	return p != nil && slices.ContainsFunc(p.section.Peers, func(x netmap.Peer) bool {
		return slices.Contains(x.Addresses, peer) && slices.ContainsFunc(x.Paths, func(h netmap.Path) bool { return h.FirstHop != x.ID })
	})
}

func (d *P2P) meetingPlan() meeting.Plan {
	p := d.plan()
	if p == nil {
		return meeting.Plan{}
	}
	return meeting.Plan{Boards: d.boards(p.outside.NostrRelays), Peers: p.peers(func(x netmap.Peer) bool {
		// One that may sleep doesn't listen there.
		return !x.Sleeps && slices.ContainsFunc(p.section.Links, func(l netmap.Link) bool { return l.Peer == x.ID && domain.HasP2P(l) })
	})}
}

func (d *P2P) boards(relays []netmap.NostrRelay) (out []meeting.Board) {
	for _, r := range relays {
		out = append(out, d.board(r))
	}
	return out
}

func (p *p2pPlan) peers(which func(netmap.Peer) bool) (out []meeting.Peer) {
	for _, x := range p.section.Peers {
		if which(x) {
			out = append(out, meeting.Peer{ID: x.ID, Key: x.WireGuardKey, Addresses: x.Addresses})
		}
	}
	return out
}

const (
	missingEvery = 5 * time.Second
	// missingFor is how long a node goes on listening once nobody is missing.
	missingFor = time.Minute
	// sessionFor is how long WireGuard uses a handshake's keys: a peer that talks has a
	// later one.
	sessionFor = 180 * time.Second
)

// missing is whether a node with a p2p link to this one may be cut off. One that is
// connected through other servers and silent counts too: nothing tells it from one that
// is gone.
func (p *p2pPlan) missing(now time.Time) bool {
	var last map[netmap.NodeID]time.Time
	return slices.ContainsFunc(p.section.Peers, func(x netmap.Peer) bool {
		if !p.links(x) || p.tunnel.LinkUp(x.ID) {
			return false
		}
		if last == nil {
			last = p.handshakes()
		}
		return !p.tunnel.Up(x) || now.Sub(last[x.ID]) > sessionFor
	})
}

// links is whether x opens a p2p link to this node.
func (p *p2pPlan) links(x netmap.Peer) bool {
	return slices.ContainsFunc(p.section.Inbound, func(in netmap.InboundLink) bool { return in.Peer == x.ID && domain.ByP2P(in) })
}

// askers are the machines that may ask at the open places. Their key is the link's.
func (p *p2pPlan) askers() (out []meeting.Peer) {
	for _, pl := range p.places() {
		if pl.Transport == p2p.Name && len(pl.Credential) == len(netmap.WireGuardPrivateKey{}) {
			out = append(out, meeting.Peer{ID: pl.Node, Place: true, Key: netmap.WireGuardPrivateKey(pl.Credential).Public()})
		}
	}
	return out
}

// listenWhileMissing listens at the meeting place, until ctx ends, while a node with
// a p2p link to this one is missing or a place is open: for all of them, so that who
// reads along doesn't learn which.
func (d *P2P) listenWhileMissing(ctx context.Context) {
	type place struct {
		relays []netmap.NostrRelay
		peers  []meeting.Peer
	}
	var at place
	leave := func() {}
	tick := time.NewTicker(missingEvery)
	defer tick.Stop()
	var missed time.Time
	for {
		var now time.Time
		select {
		case <-ctx.Done():
			return
		case now = <-tick.C:
		case <-d.applied:
			now = time.Now()
		}
		var want place
		if p := d.plan(); p != nil && len(p.outside.NostrRelays) > 0 {
			askers := p.askers()
			if len(askers) > 0 || p.missing(now) {
				missed = now
			}
			if !missed.IsZero() && now.Sub(missed) < missingFor {
				want = place{p.outside.NostrRelays, append(p.peers(p.links), askers...)}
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

// changed is nil where the plane has nothing to put in place.
func (d *P2P) changed() <-chan struct{} {
	if d == nil || d.opened == nil || !d.opened.awaited {
		return nil
	}
	return d.opened.changed
}

// layWays has lay prepare the ways to all that this node may send to outside the space,
// which Allow waits for.
func (d *P2P) layWays(lay func([]learned.Way)) {
	ways, placed := d.opened.now()
	defer placed()
	lay(append(d.outsideWays(), ways...))
}

// outsideWays are to those outside the space.
func (d *P2P) outsideWays() (out []learned.Way) {
	p := d.plan()
	if p == nil {
		return nil
	}
	for _, a := range p.outside.STUN {
		out = append(out, learned.Way{To: a})
	}
	for _, r := range p.outside.NostrRelays {
		if w := (learned.Way{TCP: true, To: r.Address}); !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// own is what no learned address may be in: the space's network, and for a server those
// it is attached to. Two devices in one house meet in its network, so a device refuses
// only itself there, and the address that is everybody's.
func (d *P2P) own() ([]netip.Prefix, error) {
	own, err := d.attached()
	if d.opened != nil {
		own = selfAndBroadcast(own)
	}
	if p := d.plan(); err == nil && p != nil {
		own = append(own, p.section.Node.IPv4Network)
	}
	return own, err
}

// selfAndBroadcast is a device's: two in one house meet in its network, so only the
// device itself is refused there, and the addresses that are everybody's (some systems
// take the first for one too). attached is each interface's address with its network.
func selfAndBroadcast(attached []netip.Prefix) (out []netip.Prefix) {
	for _, p := range attached {
		if !p.Addr().Is4() {
			continue
		}
		out = append(out, netip.PrefixFrom(p.Addr(), 32))
		if p.Bits() > 30 {
			continue
		}
		last := p.Addr().As4()
		binary.BigEndian.PutUint32(last[:], binary.BigEndian.Uint32(last[:])|uint32(1<<(32-p.Bits())-1))
		out = append(out, netip.PrefixFrom(p.Masked().Addr(), 32), netip.PrefixFrom(netip.AddrFrom4(last), 32))
	}
	return out
}

// usable are the peer's addresses this machine may learn. None is no error: the peer
// may still come by itself.
func (d *P2P) usable(addrs []netip.AddrPort) ([]netip.AddrPort, error) {
	own, err := d.own()
	if err != nil {
		return nil, err
	}
	out, _ := learned.Usable(addrs, own)
	return out, nil
}

// courier is a p2p.Courier.
type courier struct {
	ready func(peer netip.Addr) bool
	ask   func(ctx context.Context, peer netip.Addr, r p2p.Request) (p2p.Answer, error)
}

func (c courier) Ready(peer netip.Addr) bool { return c.ready(peer) }

func (c courier) Ask(ctx context.Context, peer netip.Addr, r p2p.Request) (p2p.Answer, error) {
	return c.ask(ctx, peer, r)
}

// usableOnly leaves out of the far end's answer what this machine may not learn.
func (d *P2P) usableOnly(ready func(netip.Addr) bool, ask func(context.Context, netip.Addr, p2p.Request) (p2p.Answer, error)) courier {
	return courier{ready, func(ctx context.Context, peer netip.Addr, r p2p.Request) (p2p.Answer, error) {
		a, err := ask(ctx, peer, r)
		if err != nil {
			return p2p.Answer{}, err
		}
		a.Addrs, err = d.usable(a.Addrs)
		return a, err
	}}
}

// answer is the tunnel's answer.
func (d *P2P) answer(ctx context.Context, from meeting.Peer, r p2p.Request) (p2p.Answer, error) {
	p := d.plan()
	if p == nil {
		return p2p.Answer{}, errNoP2P
	}
	var err error
	if r.Addrs, err = d.usable(r.Addrs); err != nil {
		return p2p.Answer{}, err
	}
	return d.transport.Answer(ctx, transport.Identity{Space: p.space, Node: transport.NodeID(from.ID), Place: from.Place}, r)
}

// AnswerAsked is for blobs.AnswerP2P.
func (d *P2P) AnswerAsked(ctx context.Context, from netmap.NodeID, r blobs.P2PRequest) ([]netip.AddrPort, error) {
	a, err := d.answer(ctx, meeting.Peer{ID: from}, p2p.Request(r))
	return a.Addrs, err
}

// answerNote is the meeting place's answer. A note may come minutes late, and must not
// close the link that opened meanwhile. A machine that asks at a place has another key.
func (d *P2P) answerNote(ctx context.Context, from meeting.Peer, r p2p.Request) (p2p.Answer, error) {
	if p := d.plan(); p != nil && !from.Place && p.tunnel.LinkUp(from.ID) {
		return p2p.Answer{}, errLinked
	}
	return d.answer(ctx, from, r)
}

// listener is the one that takes the peers' p2p links, if the map has any. Nothing
// in the map says where: each link has a socket of its own.
func (d *P2P) listener(s netmap.Section, reg *transport.Registry) []Listener {
	_, ok := reg.Get(p2p.Name)
	if d == nil || !ok || !domain.AnswersP2P(s) {
		return nil
	}
	return []Listener{{Key: p2p.Name, Transport: p2p.Name, Open: func(ctx context.Context, peers transport.Peers) (transport.Listener, error) {
		return d.transport.Listen(ctx, transport.ListenConfig{}, transport.Admission{Peers: peers})
	}}}
}

// openedWays are what a device's p2p links may send to.
type openedWays struct {
	// changed is signalled for the plane, which puts them in place.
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
func (o *openedWays) now() (ways []learned.Way, placed func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	waiting := o.waiting
	o.waiting = nil
	return o.grants.Ways(), func() {
		for _, w := range waiting {
			close(w)
		}
	}
}
