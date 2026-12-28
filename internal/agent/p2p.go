package agent

import (
	"context"
	"encoding/binary"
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
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/meeting"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/meeting/nostr"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p/stun"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p/tunnel"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p/udpask"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p/upnp"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// p2pLinks binds the p2p transport (package p2p) to its data plane: the
// adapters of its ports and their order. The runner says what the map in use makes of
// them.
type p2pLinks struct {
	transport *p2p.Transport
	options   p2p.Options // the transport's
	meeting   *meeting.Meeting
	// dial reaches the Nostr relays by the physical network.
	dial func(ctx context.Context, network, address string) (net.Conn, error)
	// opened is a device's (deviceP2PLinks); a worker's is nil, since its supervisor
	// keeps to what is allowed.
	opened *openedWays

	mu  sync.Mutex
	cur *p2pPlan // nil: stopped
	// deaf ends listenWhileMissing, nil while it doesn't run.
	deaf func()
}

type p2pPlan struct {
	space   transport.SpaceID
	section netmap.Section
	servers []path.Endpoint
	outside netmap.Outside
	tunnel  tunnel.Paths
	// handshakes are the peers' last.
	handshakes func() map[netmap.NodeID]time.Time
	// awaits: others have to find this node at any time.
	awaits bool
}

var (
	errNoP2P  = errors.New("agent: no p2p links here")
	errLinked = errors.New("agent: the peer has a link here already")
)

type socketControl = func(network, address string, c syscall.RawConn) error

// newP2PLinks completes o with what all have alike.
func newP2PLinks(own netmap.WireGuardPrivateKey, control socketControl, o p2p.Options) *p2pLinks {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	//archcheck:ignore logic-reaches-host until TP-386 it makes what p2p needs itself
	d := &p2pLinks{dial: (&net.Dialer{Control: control}).DialContext}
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
	o.Observers = d.observers
	o.Tunnel = usableOnly{tunnel.New(d.paths), d}
	o.Others = []p2p.Courier{usableOnly{d.meeting, d}}
	d.options, d.transport = o, p2p.New(o)
	return d
}

// workerP2PLinks are a server's: what s.AllowP2P grants its supervisor enforces,
// and its router isn't asked for a port.
func workerP2PLinks(own netmap.WireGuardPrivateKey, log *slog.Logger, s worker.Session) *p2pLinks {
	o := p2p.Options{Log: log, Allow: s.AllowP2P}
	if s.Kept != nil {
		o.Memory = s.Kept
	}
	return newP2PLinks(own, nil, o)
}

// deviceP2PLinks are bound to the physical network, as the links are. On Linux the
// kill switch and the routes know them by the mark, and on Windows the kill switch
// knows the program; on macOS each address needs a route and a rule, which the runner
// puts in place (opened).
func deviceP2PLinks(own netmap.WireGuardPrivateKey, log *slog.Logger, askRouter func() bool, m p2p.Memory) *p2pLinks {
	opened := &openedWays{grants: learned.NewGrants(time.Now()), changed: make(chan struct{}, 1), awaited: runtime.GOOS == "darwin"}
	var d *p2pLinks
	d = newP2PLinks(own, physicalControl, p2p.Options{
		Log: log, Memory: m,
		Network: func() p2p.Network { return physicalNetwork(askRouter()) },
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
	//archcheck:ignore logic-reaches-host until TP-386 it makes what p2p needs itself
	c, err := (&net.ListenConfig{Control: control}).ListenPacket(ctx, "udp4", fmt.Sprintf(":%d", port))
	if err != nil {
		return nil, err
	}
	return c.(*net.UDPConn), nil
}

func physicalNetwork(askRouter bool) (n p2p.Network) {
	r, index, err := netcfg.PhysicalDefault(netcfg.IPv4)
	if err != nil || !r.Gateway.IsValid() {
		return n
	}
	if n.Local, err = netcfg.AddressBeside(r.Gateway, index); err != nil {
		return n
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
	if _, ok := reg.Get(p2p.Name); ok && engine != nil && b != nil {
		p = &p2pPlan{
			space: transport.SpaceID(space), section: s, servers: serversOf(s, reg), outside: outsideOf(s),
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

// serversOf are the endpoints this node dials, without those by the egress interface:
// they'd see another address than the ways'.
func serversOf(s netmap.Section, reg *transport.Registry) (out []path.Endpoint) {
	for _, l := range dataplane.PathConfigFrom(s, reg, false).Table.Links {
		out = append(out, l.Endpoints...)
	}
	return out
}

// outsideOf is who outside the space this node may turn to: nobody without a p2p
// link, and nobody at an address that a link dials by the egress interface, where all
// packets go that way.
func outsideOf(s netmap.Section) (o netmap.Outside) {
	if !slices.ContainsFunc(s.Links, hasP2P) && !answersP2P(s) {
		return o
	}
	byExit := func(a netip.AddrPort) bool {
		return slices.ContainsFunc(s.Links, func(l netmap.Link) bool {
			return slices.ContainsFunc(l.Endpoints, func(e netmap.Endpoint) bool { return e.ByEgressInterface && e.Address == a })
		})
	}
	o.STUN = slices.DeleteFunc(slices.Clone(s.Outside.STUN), byExit)
	o.NostrRelays = slices.DeleteFunc(slices.Clone(s.Outside.NostrRelays), func(r netmap.NostrRelay) bool { return byExit(r.Address) })
	return o
}

// observers are the space's servers, and only where none of them answers those outside
// the space.
func (d *p2pLinks) observers() [][]p2p.Observer {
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

func (d *p2pLinks) paths() *tunnel.Paths {
	if p := d.plan(); p != nil {
		return &p.tunnel
	}
	return nil
}

func (d *p2pLinks) meetingPlan() meeting.Plan {
	p := d.plan()
	if p == nil {
		return meeting.Plan{}
	}
	return meeting.Plan{Boards: d.boards(p.outside.NostrRelays), Peers: p.peers(func(x netmap.Peer) bool {
		// One that may sleep doesn't listen there.
		return !x.Sleeps && slices.ContainsFunc(p.section.Links, func(l netmap.Link) bool { return l.Peer == x.ID && hasP2P(l) })
	})}
}

func (d *p2pLinks) boards(relays []netmap.NostrRelay) (out []meeting.Board) {
	for _, r := range relays {
		out = append(out, nostr.Relay{URL: r.URL, Address: r.Address, Dial: d.dial})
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
	return slices.ContainsFunc(p.section.Inbound, func(in netmap.InboundLink) bool { return in.Peer == x.ID && isP2PInbound(in) })
}

// listenWhileMissing listens at the meeting place, until ctx ends, while a node with
// a p2p link to this one is missing: for all of them, so that who reads along doesn't
// learn which.
func (d *p2pLinks) listenWhileMissing(ctx context.Context) {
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
		}
		var want place
		if p := d.plan(); p != nil && len(p.outside.NostrRelays) > 0 {
			if p.missing(now) {
				missed = now
			}
			if !missed.IsZero() && now.Sub(missed) < missingFor {
				want = place{p.outside.NostrRelays, p.peers(p.links)}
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

func isP2PInbound(in netmap.InboundLink) bool { return in.Transport == p2p.Name }

func isP2P(e netmap.Endpoint) bool { return e.Transport == p2p.Name }

func hasP2P(l netmap.Link) bool { return slices.ContainsFunc(l.Endpoints, isP2P) }

// onlyP2P: the link may well never open.
func onlyP2P(l netmap.Link) bool {
	return hasP2P(l) && !slices.ContainsFunc(l.Endpoints, func(e netmap.Endpoint) bool { return !isP2P(e) })
}

// answersP2P: a neighbor dials this node over p2p.
func answersP2P(s netmap.Section) bool {
	return slices.ContainsFunc(s.Inbound, func(in netmap.InboundLink) bool { return in.Transport == p2p.Name })
}

// spareNeighbors are those whose link may well never open while their traffic has another
// path.
func spareNeighbors(s netmap.Section) (out []path.NodeID) {
	for _, l := range s.Links {
		elsewhere := slices.ContainsFunc(s.Peers, func(p netmap.Peer) bool {
			return p.ID == l.Peer && slices.ContainsFunc(p.Paths, func(h netmap.Path) bool { return h.FirstHop != l.Peer })
		})
		if onlyP2P(l) && elsewhere {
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

// outsideWays are to those outside the space.
func (d *p2pLinks) outsideWays() (out []firewall.LearnedWay) {
	p := d.plan()
	if p == nil {
		return nil
	}
	for _, a := range p.outside.STUN {
		out = append(out, firewall.LearnedWay{To: a})
	}
	for _, r := range p.outside.NostrRelays {
		if w := (firewall.LearnedWay{TCP: true, To: r.Address}); !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// own is what no learned address may be in: the space's network, and for a server those
// it is attached to. Two devices in one house meet in its network, so a device refuses
// only itself there, and the address that is everybody's.
func (d *p2pLinks) own() ([]netip.Prefix, error) {
	own, err := learned.Attached()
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
func (d *p2pLinks) usable(addrs []netip.AddrPort) ([]netip.AddrPort, error) {
	own, err := d.own()
	if err != nil {
		return nil, err
	}
	out, _ := learned.Usable(addrs, own)
	return out, nil
}

// usableOnly leaves out of the far end's answer what this machine may not learn.
type usableOnly struct {
	p2p.Courier
	d *p2pLinks
}

func (u usableOnly) Ask(ctx context.Context, peer netip.Addr, r p2p.Request) (p2p.Answer, error) {
	a, err := u.Courier.Ask(ctx, peer, r)
	if err != nil {
		return p2p.Answer{}, err
	}
	a.Addrs, err = u.d.usable(a.Addrs)
	return a, err
}

// answer is the tunnel's answer.
func (d *p2pLinks) answer(ctx context.Context, from netmap.NodeID, r p2p.Request) (p2p.Answer, error) {
	p := d.plan()
	if p == nil {
		return p2p.Answer{}, errNoP2P
	}
	var err error
	if r.Addrs, err = d.usable(r.Addrs); err != nil {
		return p2p.Answer{}, err
	}
	return d.transport.Answer(ctx, transport.Identity{Space: p.space, Node: transport.NodeID(from)}, r)
}

// answerAsked is for blobs.AnswerP2P.
func (d *p2pLinks) answerAsked(ctx context.Context, from netmap.NodeID, r blobs.P2PRequest) ([]netip.AddrPort, error) {
	a, err := d.answer(ctx, from, p2p.Request(r))
	return a.Addrs, err
}

// answerNote is the meeting place's answer. A note may come minutes late, and must not
// close the link that opened meanwhile.
func (d *p2pLinks) answerNote(ctx context.Context, from netmap.NodeID, r p2p.Request) (p2p.Answer, error) {
	if p := d.plan(); p != nil && p.tunnel.LinkUp(from) {
		return p2p.Answer{}, errLinked
	}
	return d.answer(ctx, from, r)
}

// listener is the one that takes the peers' p2p links, if the map has any. Nothing
// in the map says where: each link has a socket of its own.
func (d *p2pLinks) listener(s netmap.Section, reg *transport.Registry) []Listener {
	_, ok := reg.Get(p2p.Name)
	if d == nil || !ok || !answersP2P(s) {
		return nil
	}
	return []Listener{{Key: p2p.Name, Transport: p2p.Name, Open: func(ctx context.Context, peers transport.Peers) (transport.Listener, error) {
		return d.transport.Listen(ctx, transport.ListenConfig{}, transport.Admission{Peers: peers})
	}}}
}

// openedWays are what a device's p2p links may send to.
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
