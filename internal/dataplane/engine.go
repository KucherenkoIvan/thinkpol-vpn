package dataplane

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"runtime"
	"slices"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/router"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/wg"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// OverlayDevice has every peer that isn't the exit node of a chain in use; such
// exit nodes get a device each.
const OverlayDevice = "overlay"

var ErrEngineClosed = errors.New("dataplane: engine closed")

// Step is a snake_case code, like every other code a status holds.
type Step string

const (
	StepSection    Step = "section" // the section can't run here: another node's (nothing changed), no IPv4 address, MTU
	StepRemovals   Step = "removals"
	StepInterface  Step = "interface"
	StepDevices    Step = "devices"
	StepRouter     Step = "router"
	StepRouteTable Step = "route_table"
)

type EngineConfig struct {
	// ID is the node's id in the space: every section applied must be its.
	ID netmap.NodeID
	// Space is never zero; links accepted from another space are refused.
	Space        transport.SpaceID
	WireGuardKey netmap.WireGuardPrivateKey
	Registry     *transport.Registry
	// The engine owns TUN once NewEngine succeeds.
	TUN tun.Device
	// The engine owns Interface once NewEngine succeeds. Nil leaves the TUN
	// alone: in-process tests, and platforms where the OS configures it
	// (Android's VpnService, Apple's NetworkExtension).
	Interface InterfaceConfigurator
	// Default DefaultMTURaiseHold.
	MTURaiseHold time.Duration
	// Its Space is set from Space above.
	Path path.Options
	// At debug level Log may quote the map: keep it local. The path layer logs
	// here too, unless Path has its own.
	Log *slog.Logger
	// Blobs returns false while the node doesn't have the blob; the engine
	// checks size and SHA-256 itself. Called with the engine locked: it must not
	// call back into the engine. Nil: geoip rules match nothing.
	Blobs func(netmap.BlobRef) ([]byte, bool)
	// StandIn returns the blob of a kind and name the node held before, for a
	// reference Blobs doesn't have yet: rules keep using the previous list until
	// its successor is verified. Called with the engine locked, like Blobs.
	StandIn func(kind netmap.BlobKind, name string) (netmap.BlobRef, []byte, bool)
	// Listens is whether thinkpol has its port (blobs.Port) at one of the node's overlay
	// addresses. Asked for each packet from a peer that only comes for the node's exit. Nil:
	// it never has.
	Listens func(netip.Addr) bool
	// Rules is the member's own choice, until SetRules replaces it.
	Rules rules.Local
	// SuspendIdleLinks is OwnSettings'.
	SuspendIdleLinks bool
	// ClosedOff: the node runs in a worker, whose namespace the supervisor's tables
	// confine. So its network stack may safely forward and NAT, and the node is its
	// space's exit when its section allows egress: packets for outside the overlay go
	// to the TUN. And nobody works on the machine, so it needs no resolver of its own.
	ClosedOff bool
	// Outlet makes the node its space's exit, when its section allows egress, where it
	// isn't closed off. It is called with the engine locked: it must not call back into the
	// engine. Nil: such a node never is.
	Outlet Outlet
	// EgressInterface: an endpoint with ByEgressInterface leaves by an interface of its
	// own here. Without it such an endpoint is skipped.
	EgressInterface bool
	// The engine owns RouteTable once NewEngine succeeds. Nil leaves the OS
	// routing alone: servers' workers, tests, and platforms where the OS takes
	// the routes with the TUN.
	RouteTable RouteTable
	// The engine owns Repeater once NewEngine succeeds. Nil: the node carries no broadcasts,
	// whatever its map says.
	Repeater Repeater
	// LAN: the tunnel takes the overlay alone, whatever the rules say.
	LAN bool
	// DNS is called with the engine locked: it must not call back into the
	// engine.
	DNS Resolver
	// TableFault is for tests only: asked with the engine locked before the
	// router takes each table, an error fails that table.
	TableFault func() error
}

// Engine is one space's data plane on a node (docs/design/overlay.md "Data
// plane").
//
//	TUN ──► router ──► WireGuard (per egress) ──► path.Bind ──► path.Node ──► links
//
// Every WireGuard device has a Bind of the engine's node as its only network:
// no socket, no listen port.
type Engine struct {
	cfg     EngineConfig
	tunName string
	node    *path.Node
	router  *router.Router
	waiting *waitingRoom
	sites   SiteTUN // nil for a TUN that is none
	// layout and ruleRoutes, unless a test swaps them.
	assign func(OverlayConfig) map[string][]devicePeer
	rules  func(egresses map[string]*router.Egress) []router.Route

	// serial orders Apply, SetRules, ReloadRules and Close; mu guards the
	// state, and is let go while the OS routing table changes (seconds,
	// at a country's size) so Status and Inbound don't wait for it.
	serial sync.Mutex
	// ctx ends with Close.
	ctx    context.Context
	cancel context.CancelFunc
	// Closed when the interface's watcher has stopped; nil without an Interface.
	interfaceWatched chan struct{}
	// linkEvents wakes followLinks; linksFollowed is closed once it has stopped.
	linkEvents    chan struct{}
	linksFollowed chan struct{}

	mu      sync.Mutex
	closed  bool
	devices deviceSet
	routes  osRoutes
	inbound map[string]*transport.PeerTable
	links   map[string][]transport.PeerLink // last applied, by transport

	// section is the last one an Apply ran, for followLinks to apply again at a
	// new MTU; whole is whether it applied whole: if not, followLinks only
	// lowers the MTU.
	section *netmap.Section
	whole   bool
	budgets LinkBudgets

	// What runs now.
	mtu      int
	ipv6Off  error
	local    []netip.Addr
	networks []netip.Prefix
	exit     bool // the section allows egress, and the node has a way to be an exit
	skipped  []Skip
	lastErr  Step
	// tracing is nil between Applies.
	tracing   *applyTrace
	lastApply *ApplyTrace
	// routedExit is whether the router's table forwards.
	routedExit bool
	// ifc is the configuration in place, nil before the first Apply that set it.
	ifc          *InterfaceConfig
	ifcReapplies uint64

	ownRules     rules.Local
	suspendIdle  bool
	ruleInput    *ruleInput
	ruleNetworks []netip.Prefix
	chainExit    map[string]netmap.NodeID // chains whose exit is a usable peer
	usedExits    map[netmap.NodeID]bool   // their exits the rules send traffic to
	overlay      *OverlayConfig           // the last section's, and its paths, for recompiling
	paths        []path.Peer
	routedRules  RuleStatus // what the router's table enforces
	ruleTable    *rules.Table
	ruleStatus   RuleStatus
	geoipSets    map[[32]byte]*lists.Set // decoded, by hash

	endpoints []netip.Addr
	// nodes are the other nodes' overlay addresses.
	nodes     []netip.Addr
	nameRules *rules.Names
	toldNames *rules.Names // nameRules at the last updateDNS

	// What the resolver needs of the last section.
	egress    bool
	spaceName string
	ownName   string
	peerNames map[netmap.NodeID]string
	// exitOnly are the addresses of the section's peers marked so (netmap.Peer.ExitOnly).
	exitOnly []netip.Addr
	// hearers are the peers marked so (netmap.Peer.Hears).
	hearers []router.Hearer
}

// NewEngine's engine carries nothing until the first Apply. On error the
// caller keeps the TUN, the Interface, the RouteTable and the Repeater, and closes them.
func NewEngine(cfg EngineConfig) (*Engine, error) {
	switch {
	case cfg.ID.IsZero():
		return nil, errors.New("dataplane: engine needs the node's id")
	case cfg.Space == transport.SpaceID{}:
		return nil, errors.New("dataplane: engine needs the space's id")
	case cfg.WireGuardKey == (netmap.WireGuardPrivateKey{}):
		return nil, errors.New("dataplane: engine needs the node's WireGuard key")
	case cfg.Registry == nil || cfg.TUN == nil:
		return nil, errors.New("dataplane: engine needs a transport registry and a TUN")
	}
	name, err := cfg.TUN.Name()
	if err != nil {
		return nil, fmt.Errorf("dataplane: TUN name: %w", err)
	}
	if cfg.MTURaiseHold <= 0 {
		cfg.MTURaiseHold = DefaultMTURaiseHold
	}
	linkEvents := make(chan struct{}, 1)
	opts := cfg.Path
	opts.Space, opts.Links = cfg.Space, linkOptions(cfg.Registry, opts.Links)
	if opts.Log == nil {
		opts.Log = cfg.Log
	}
	onLinks := opts.OnLinks
	opts.OnLinks = func() {
		select {
		case linkEvents <- struct{}{}:
		default:
		}
		if onLinks != nil {
			onLinks()
		}
	}
	waiting := newWaitingRoom(cfg.WireGuardKey.Public())
	opts.OnAsk = waiting.answer
	onVersion := opts.OnVersion
	opts.OnVersion = func(from path.NodeID, version uint64) {
		waiting.heardVersion(netmap.NodeID(from), version)
		if onVersion != nil {
			onVersion(from, version)
		}
	}
	node, err := path.NewNode(path.NodeID(cfg.ID), opts)
	if err != nil {
		return nil, err
	}
	e := &Engine{
		cfg:         cfg,
		tunName:     name,
		node:        node,
		waiting:     waiting,
		router:      router.New(cfg.TUN),
		inbound:     make(map[string]*transport.PeerTable),
		links:       make(map[string][]transport.PeerLink),
		ownRules:    cfg.Rules,
		suspendIdle: cfg.SuspendIdleLinks,
		geoipSets:   make(map[[32]byte]*lists.Set),

		linkEvents:    linkEvents,
		linksFollowed: make(chan struct{}),
	}
	if e.sites, _ = cfg.TUN.(SiteTUN); e.sites != nil {
		e.sites.Carry(e.router.Send)
	}
	e.assign, e.rules = e.layout, e.ruleRoutes
	e.devices = deviceSet{key: cfg.WireGuardKey, router: e.router, node: node, log: cfg.Log, byName: map[string]*egressDevice{}}
	e.routes = osRoutes{table: cfg.RouteTable, mu: &e.mu, warn: e.warn}
	e.ctx, e.cancel = context.WithCancel(context.Background())
	if cfg.Interface != nil {
		e.interfaceWatched = make(chan struct{})
		go e.watchInterface()
	}
	go e.followLinks()
	return e, nil
}

func overlayOnly(oc OverlayConfig) map[string][]devicePeer {
	peers := make([]devicePeer, 0, len(oc.Peers))
	for _, p := range oc.Peers {
		peers = append(peers, devicePeer{OverlayPeer: p, AllowedIPs: hostPrefixes(p.Addresses)})
	}
	return map[string][]devicePeer{OverlayDevice: peers}
}

func hostPrefixes(addrs []netip.Addr) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out
}

// Apply makes the engine carry the node's section s. What can't be used safely
// is skipped entry by entry (Status.Skipped), never the whole section.
//
// A section of another node changes nothing. Otherwise revocation never waits:
// the path table, the listeners' tables and the removal of peers and addresses
// the section no longer allows go first, even when the section can't run here
// or a later step fails. After a failed step the engine runs the earlier steps
// of the new section and the rest of the previous one. Applying the same
// section again, or a newer one, converges.
func (e *Engine) Apply(ctx context.Context, s netmap.Section) error {
	return e.applyWith(ctx, s, nil)
}

// OwnSettings are what the node's side adds to a section. Links and RedialInterval are
// EngineConfig.Path's.
type OwnSettings struct {
	Rules          rules.Local
	Links          map[string]path.LinkOptions
	RedialInterval time.Duration
	// SuspendIdleLinks has every link suspend (path.Link.Suspends) of which the map says
	// nothing, but on a node that others get through.
	SuspendIdleLinks bool
	// Picked is the node whose link's first endpoints are to be tried at once
	// (path.Node.TryPreferred); zero is none.
	Picked netmap.NodeID
}

// ApplyOwn is Apply that takes own at the same moment, in place of what the engine had: a
// map may change both.
func (e *Engine) ApplyOwn(ctx context.Context, s netmap.Section, own OwnSettings) error {
	return e.applyWith(ctx, s, &own)
}

func (e *Engine) applyWith(ctx context.Context, s netmap.Section, own *OwnSettings) error {
	e.serial.Lock()
	defer e.serial.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return ErrEngineClosed
	}
	if own != nil {
		e.ownRules, e.suspendIdle = own.Rules, own.SuspendIdleLinks
		e.node.SetLinks(linkOptions(e.cfg.Registry, own.Links), own.RedialInterval)
		e.node.TryPreferred(path.NodeID(own.Picked))
	}
	return e.applyLocked(ctx, s)
}

// applyLocked keeps the section for followLinks even when it failed:
// re-applying an older one would bring back what the failed one revoked.
func (e *Engine) applyLocked(ctx context.Context, s netmap.Section) error {
	e.tracing = newApplyTrace(time.Now())
	step, err := e.apply(ctx, s, 0)
	e.lastErr, e.section, e.whole = "", &s, err == nil
	if err != nil {
		e.lastErr = step
		e.debug("apply failed", "step", step, "err", err)
	}
	tr := e.tracing.done(e.lastErr)
	e.tracing, e.lastApply = nil, &tr
	e.updateDNS()
	e.updateOutlet()
	return err
}

func (e *Engine) LastApply() (ApplyTrace, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lastApplyLocked()
}

func (e *Engine) lastApplyLocked() (ApplyTrace, bool) {
	if e.lastApply == nil {
		return ApplyTrace{}, false
	}
	tr := *e.lastApply
	tr.Steps = slices.Clone(tr.Steps)
	return tr, true
}

// mtu 0 means mapMTU's.
func (e *Engine) apply(ctx context.Context, s netmap.Section, mtu int) (Step, error) {
	if s.Node.ID != e.cfg.ID {
		err := fmt.Errorf("dataplane: section of node %s, not %s", s.Node.ID, e.cfg.ID)
		e.tracing.mark(StepSection, err)
		return StepSection, err
	}
	e.egress, e.spaceName, e.ownName = s.Node.Egress, s.SpaceName, s.Node.Name
	e.peerNames = make(map[netmap.NodeID]string, len(s.Peers))
	var exitOnly, hears []netip.Addr
	for _, p := range s.Peers {
		e.peerNames[p.ID] = p.Name
		if p.ExitOnly {
			exitOnly = append(exitOnly, p.Addresses...)
		}
		if p.Hears {
			hears = append(hears, p.Addresses...)
		}
	}
	hearers := slices.DeleteFunc(slices.Clone(e.hearers), func(h router.Hearer) bool { return !slices.Contains(hears, h.V4) })
	if !slices.Equal(e.exitOnly, exitOnly) || len(hearers) < len(e.hearers) {
		before, heard := e.exitOnly, e.hearers
		e.exitOnly, e.hearers = exitOnly, hearers
		if err := e.setTable(); err != nil { // now, for a later step may fail
			e.exitOnly, e.hearers = before, heard // the next apply tries again
			e.tracing.mark(StepRouter, err)
			return StepRouter, err
		}
	}
	pc, in, oc, ocErr := e.configsOf(s, mtu)
	e.links = in.Links
	for _, id := range e.waiting.follow(s) {
		e.node.HangUp(path.NodeID(id)) // before its secret changes hands, which would cut the notice off
	}
	e.setInbound()
	e.node.Update(pc.Table)
	e.tracing.mark(StepSection, ocErr)
	if ocErr != nil {
		err := e.devices.remove(e.devices.sectionPeers(s), false, pc.Peers, e.setTable)
		e.tracing.mark(StepRemovals, err)
		if err != nil {
			return StepRemovals, err
		}
		return StepSection, ocErr
	}
	e.chainExit = chainExits(s.Chains, oc.Peers)
	_ = e.compileRules(ruleInputOf(s), oc.Networks) // an unavailable preset is in Status
	e.tracing.mark(StepRules, nil)
	return e.routes.around(ctx, func() (Step, error) {
		e.overlay, e.paths = &oc, pc.Peers
		e.endpoints, e.nodes = bypassOf(pc.dialedEndpoints(e.cfg.Registry)), nodesOf(s, oc)
		return e.carry(ctx, s.Node, oc)
	}, e.routeTableWant, e.tracing)
}

// setInbound leaves out the places that are over.
func (e *Engine) setInbound() {
	for name, links := range e.links {
		e.links[name] = slices.DeleteFunc(links, e.waiting.isOver)
	}
	for name, table := range e.inbound {
		table.Set(e.links[name])
	}
}

// mtu 0 means mapMTU's, and followLinks is woken to raise it later if the
// links allow more. The error is the overlay's: the section can't run here.
func (e *Engine) configsOf(s netmap.Section, mtu int) (PathConfig, InboundConfig, OverlayConfig, error) {
	pc := PathConfigFrom(s, e.cfg.Registry, e.cfg.EgressInterface)
	for i := range pc.Table.Links {
		to := &pc.Table.Links[i]
		at := slices.IndexFunc(s.Links, func(l netmap.Link) bool { return l.Peer == netmap.NodeID(to.Node) })
		to.Suspends = suspends(s, s.Links[at], e.suspendIdle, e.cfg.ClosedOff)
	}
	in, b := AcceptedInbound(s, e.cfg.Registry, e.cfg.Space)
	b.budgetAndDropTooSmall(&pc, nil)
	if mtu == 0 {
		mtu = e.mapMTU(b)
		select {
		case e.linkEvents <- struct{}{}:
		default:
		}
	}
	e.budgets = b
	oc, ocErr := OverlayConfigFrom(s, e.cfg.WireGuardKey.Public(), mtu)
	details := slices.Concat(pc.Skipped, in.Skipped, oc.Skipped)
	for _, d := range details {
		e.debug("skipped", "entry", d.Error())
	}
	e.skipped = skips(details)
	return pc, in, oc, ocErr
}

// carry does the revocations first.
func (e *Engine) carry(ctx context.Context, node netmap.NodeSettings, oc OverlayConfig) (Step, error) {
	want := e.assign(oc)
	err := e.devices.remove(want, true, e.paths, e.setTable)
	e.tracing.mark(StepRemovals, err)
	if err != nil {
		return StepRemovals, err
	}
	var hearers []router.Hearer
	if e.cfg.Repeater != nil {
		hearers = oc.hearers()
	}
	if e.cfg.Interface != nil {
		ifc := InterfaceConfig{Name: e.tunName, Addrs: slices.Clone(oc.Addrs), MTU: oc.MTU, Up: true, Broadcasts: len(hearers) > 0}
		err := e.cfg.Interface.Apply(ctx, ifc)
		e.tracing.mark(StepInterface, err)
		if err != nil {
			return StepInterface, fmt.Errorf("dataplane: overlay interface: %w", err)
		}
		e.ifc = &ifc
	}
	e.mtu, e.ipv6Off, e.local, e.networks, e.hearers = oc.MTU, oc.IPv6Off, oc.Local, oc.Networks, hearers
	e.exit = node.Egress && (e.cfg.ClosedOff || e.cfg.Outlet != nil)
	err = e.devices.add(want, e.paths, oc.MTU)
	e.tracing.mark(StepDevices, err)
	if err != nil {
		return StepDevices, err
	}
	err = e.setTable()
	e.tracing.mark(StepRouter, err)
	if err != nil {
		return StepRouter, err
	}
	return "", nil
}

// macOS routes the utun's own address into the utun (see
// router.Table.ReflectLocal).
const reflectLocal = runtime.GOOS == "darwin"

func (e *Engine) table() router.Table {
	// A node that isn't closed off never forwards the OS's traffic: only its own
	// addresses may speak through it.
	t := router.Table{Overlay: e.networks, Local: e.local, ReflectLocal: reflectLocal, LocalSourcesOnly: !e.cfg.ClosedOff,
		ExitOnly: e.exitOnly, NodePort: blobs.Port, Listens: e.cfg.Listens}
	egresses := make(map[string]*router.Egress, e.devices.len())
	for name, d := range e.devices.all() {
		egresses[name] = d.egress
		for _, p := range d.peers {
			for _, a := range p.Addresses {
				t.Peers = append(t.Peers, router.Route{Prefix: netip.PrefixFrom(a, a.BitLen()), Egress: d.egress})
			}
		}
	}
	if e.rules != nil {
		t.Rules = e.rules(egresses)
	}
	t.Broadcasts = e.broadcasts(t.Peers)
	if e.sites != nil {
		t.Named = e.chainEgresses(egresses)
	}
	if e.exit && !e.cfg.ClosedOff {
		t.Outlet = e.cfg.Outlet.Send
		return t
	}
	// The space's nodes are the overlay device's peers;
	// a chain's exit device carries replies from its exit, never
	// traffic for this node to forward.
	if d := e.devices.get(OverlayDevice); e.exit && d != nil {
		t.Forward = []*router.Egress{d.egress}
	}
	return t
}

func (e *Engine) broadcasts(peers []router.Route) router.Broadcasts {
	if len(e.hearers) == 0 {
		return router.Broadcasts{}
	}
	b := router.Broadcasts{Hearers: e.hearers, Own: hearerOf(e.local), Address: broadcastOf(e.networks[0]), MTU: e.mtu}
	if b.Address == b.Own.V4 || slices.ContainsFunc(peers, func(r router.Route) bool { return r.Prefix.Addr() == b.Address }) {
		b.Address = netip.Addr{}
	}
	networks := e.ownRules.LocalNetwork
	if e.cfg.LAN {
		networks = []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}
	}
	if len(networks) > 0 {
		b.Repeat = func(p []byte) { e.cfg.Repeater.Repeat(p, networks) }
	}
	return b
}

func hearerOf(addresses []netip.Addr) (h router.Hearer) {
	for _, a := range addresses {
		if a.Is4() {
			h.V4 = a
		} else {
			h.V6 = a
		}
	}
	return h
}

// broadcastOf is the last address of an IPv4 network.
func broadcastOf(n netip.Prefix) netip.Addr {
	a := n.Masked().Addr().As4()
	for i := n.Bits(); i < 32; i++ {
		a[i/8] |= 0x80 >> (i % 8)
	}
	return netip.AddrFrom4(a)
}

func (e *Engine) debug(msg string, args ...any) {
	if e.cfg.Log != nil {
		e.cfg.Log.Debug(msg, args...)
	}
}

// Serve blocks until the listener or the engine closes. Open the listener with
// Inbound(transportName) as its peers.
func (e *Engine) Serve(transportName string, l transport.Listener) error {
	return e.node.Serve(transportName, l)
}

// Inbound is the links the section accepts over a transport, kept current by
// Apply.
func (e *Engine) Inbound(transportName string) transport.Peers {
	e.mu.Lock()
	defer e.mu.Unlock()
	t := e.inbound[transportName]
	if t == nil {
		t = transport.NewPeerTable(e.links[transportName]...)
		e.inbound[transportName] = t
	}
	return t
}

// DropExpired drops the inbound links whose time is over, the places whose machine
// has come in, and the requests of ended places. Call it now and then.
func (e *Engine) DropExpired() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, t := range e.inbound {
		t.DropExpired()
	}
	for _, links := range e.links {
		if slices.ContainsFunc(links, e.waiting.isOver) {
			e.setInbound()
			break
		}
	}
	e.waiting.dropEnded()
}

// Status holds no network addresses but the overlay's, and nothing quoted from
// the map but its peers' names: what was skipped and what failed come from fixed
// vocabularies.
type Status struct {
	// ReadAt is when the status was read, before any of it. Measure ages in it
	// to ReadAt, never to a later clock reading, which would add the time in
	// between.
	ReadAt time.Time
	// MTU is 0 before the first Apply that got that far.
	MTU       int
	IPv6      bool
	IPv6Off   IPv6Off
	Peers     []PeerStatus
	Neighbors []path.NeighborStatus
	Egresses  []router.EgressStatus
	Skipped   []Skip
	// LastApplyError is empty if the last Apply succeeded.
	LastApplyError Step
	Router         router.Counters
	Path           path.Counters
	Rules          RuleStatus
	// Exit says the node forwards its peers' internet traffic.
	Exit       bool
	RouteTable RouteTableStatus
	// InterfaceReapplies counts successful re-applies after the interface's link
	// came up; most change nothing.
	InterfaceReapplies uint64
	// NamesUnanswered is Resolver.Unanswered.
	NamesUnanswered bool
}

type PeerStatus struct {
	ID netmap.NodeID
	// Name is empty in a server's status: its section holds no names.
	Name      string
	Device    string
	Addresses []netip.Addr
	// FirstHop is zero before the first packet, and while no path to the peer
	// works.
	FirstHop netmap.NodeID
	// Exit says the peer is the exit node of a chain the routing rules use.
	Exit          bool
	LastHandshake time.Time
	// HandshakePendingSince is when the first initiation still unanswered was
	// sent.
	HandshakePendingSince time.Time
	// FirstInitiationSinceLinkUp counts only initiations sent since the first
	// hop's link came up: zero while it is down, and while nothing was sent
	// since.
	FirstInitiationSinceLinkUp time.Time
	RxBytes, TxBytes           uint64
}

// ExitHandshakeDeadline is three initiations in a row unanswered (WireGuard
// sends one every RekeyTimeout, 5 s), so one lost packet doesn't flip health.
// A session that dies under traffic is noticed after about 30 s: WireGuard
// re-initiates after 15 s of silence, then this runs. The last handshake's age
// can't be the test: without persistent keepalive an idle exit's grows old on
// a healthy device.
const ExitHandshakeDeadline = 3 * wg.RekeyTimeout

func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.statusLocked()
}

// StatusAndLastApply reads both under one lock, so they agree.
func (e *Engine) StatusAndLastApply() (Status, ApplyTrace, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	tr, ok := e.lastApplyLocked()
	return e.statusLocked(), tr, ok
}

func (e *Engine) statusLocked() Status {
	s := Status{
		ReadAt:         time.Now(),
		MTU:            e.mtu,
		IPv6:           e.mtu > 0 && e.ipv6Off == nil,
		Neighbors:      e.node.Neighbors(),
		Egresses:       e.router.Egresses(),
		Skipped:        slices.Clone(e.skipped),
		LastApplyError: e.lastErr,
		Router:         e.router.Counters(),
		Path:           e.node.Counters(),
		Rules:          e.routedRules,
		Exit:           e.routedExit,
		RouteTable:     e.routes.status(),

		InterfaceReapplies: e.ifcReapplies,
		NamesUnanswered:    e.cfg.DNS != nil && e.cfg.DNS.Unanswered(),
	}
	linkUp := make(map[path.NodeID]time.Time, len(s.Neighbors))
	for _, n := range s.Neighbors {
		if n.State == path.Up {
			linkUp[n.Node] = n.UpSince
		}
	}
	s.Rules.Skipped = slices.Clone(s.Rules.Skipped)
	if e.ipv6Off != nil {
		s.IPv6Off = ipv6OffCode(e.ipv6Off)
	}
	for name, d := range e.devices.all() {
		reported := make(map[netmap.WireGuardKey]wg.PeerStatus)
		if peers, err := d.wg.Peers(); err == nil {
			for _, p := range peers {
				reported[p.Key] = p
			}
		}
		for _, p := range d.peers {
			r := reported[p.Key]
			ps := PeerStatus{
				ID: p.ID, Name: e.peerNames[p.ID], Device: name, Addresses: slices.Clone(p.Addresses), Exit: name == exitDevice(p.ID),
				LastHandshake: r.LastHandshake, HandshakePendingSince: r.HandshakePendingSince, RxBytes: r.RxBytes, TxBytes: r.TxBytes,
			}
			hop, _, works := d.wg.Bind().Current(path.NodeID(p.ID))
			if works {
				ps.FirstHop = netmap.NodeID(hop)
			}
			if up, ok := linkUp[hop]; ok {
				ps.FirstInitiationSinceLinkUp = d.wg.FirstInitiationSince(p.Key, up)
			}
			s.Peers = append(s.Peers, ps)
		}
	}
	slices.SortFunc(s.Peers, func(a, b PeerStatus) int { return slices.Compare(a.ID[:], b.ID[:]) })
	return s
}

func (e *Engine) TUNName() string { return e.tunName }

// SetMapVersion sets the map version ([netmap.Header.Order]) the engine tells its
// neighbors (path.Node.SetVersion).
func (e *Engine) SetMapVersion(v uint64) { e.node.SetVersion(v) }

// TellMapVersion is path.Node.TellVersion.
func (e *Engine) TellMapVersion(to netmap.NodeID) { e.node.TellVersion(path.NodeID(to)) }

// LinkUp reports whether a link to node is up. It doesn't wait for an Apply.
func (e *Engine) LinkUp(node netmap.NodeID) bool { return e.node.LinkUp(path.NodeID(node)) }

// Linked reports whether any link is up.
func (e *Engine) Linked() bool { return e.node.Linked() }

// Rest is path.Node.Rest.
func (e *Engine) Rest(rests bool) <-chan struct{} { return e.node.Rest(rests) }

// Moved is path.Node.Moved.
func (e *Engine) Moved(online bool) { e.node.Moved(online) }

// Refresh is path.Node.Refresh.
func (e *Engine) Refresh() <-chan struct{} { return e.node.Refresh() }

func (e *Engine) Close() error {
	e.cancel()
	if e.interfaceWatched != nil {
		<-e.interfaceWatched
	}
	<-e.linksFollowed
	e.serial.Lock()
	defer e.serial.Unlock()
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	devices := e.devices.take()
	e.mu.Unlock()

	if e.cfg.Outlet != nil {
		e.cfg.Outlet.Update(OutletConfig{})
	}
	var errs []error
	// Routing goes back to the OS first: nothing goes on into a TUN
	// that is closing.
	if e.cfg.RouteTable != nil {
		errs = append(errs, e.cfg.RouteTable.Close())
	}
	for _, d := range devices {
		errs = append(errs, d.wg.Close())
	}
	errs = append(errs, e.router.Close(), e.node.Close())
	if e.cfg.Repeater != nil {
		errs = append(errs, e.cfg.Repeater.Close())
	}
	if e.cfg.Interface != nil {
		errs = append(errs, e.cfg.Interface.Close())
	}
	return errors.Join(errs...)
}
