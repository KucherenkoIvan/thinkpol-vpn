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

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/router"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/wg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// OverlayDevice is the name of the WireGuard device (and router egress)
// for device-to-device peers. Chains get a device each (TP-030).
const OverlayDevice = "overlay"

// ErrEngineClosed is returned by a closed engine.
var ErrEngineClosed = errors.New("dataplane: engine closed")

// Step is a step of Apply, as Status.LastApplyError names a failed one: a
// snake_case code, like every other code a status holds.
type Step string

// The steps of Apply.
const (
	StepSection   Step = "section"   // the section can't run here: another node's (nothing changed), no IPv4 address, MTU
	StepRemovals  Step = "removals"  // taking away peers the section no longer allows
	StepInterface Step = "interface" // the TUN's addresses and MTU (the InterfaceConfigurator)
	StepDevices   Step = "devices"   // WireGuard devices and their Binds' peers
	StepRouter    Step = "router"    // the router's table
	// StepRouteTable is the OS routing table (route-table mode).
	StepRouteTable Step = "route_table"
)

// EngineConfig is what an engine runs on.
type EngineConfig struct {
	// ID is the node's id in the space: every section applied must be its.
	ID netmap.NodeID
	// Space is the space the engine serves (never zero); links accepted
	// from another space are refused.
	Space        transport.SpaceID
	WireGuardKey netmap.WireGuardPrivateKey
	Registry     *transport.Registry
	// TUN is the overlay interface: a real TUN (package tun), or a virtual
	// one in tests. The engine owns it once NewEngine succeeds.
	TUN tun.Device
	// Interface sets the TUN's addresses, MTU and link state; the engine
	// owns it once NewEngine succeeds. Nil leaves the TUN alone: in-process
	// tests, and platforms where the OS configures the TUN it hands over
	// (Android's VpnService, Apple's NetworkExtension).
	Interface InterfaceConfigurator
	// LinkMTU is the MTU of the network under the node's links, IP header
	// included, when the node knows it: it caps what the map says of each
	// link. 0 leaves each link the map's, or its transport's default
	// (LinkBudgets).
	LinkMTU int
	// MTURaiseHold is how long the links that carry traffic must allow a
	// larger overlay MTU before it is raised (default
	// DefaultMTURaiseHold).
	MTURaiseHold time.Duration
	// Path tunes the path layer; its Space is set from Space.
	Path path.Options
	// Log gets WireGuard's errors and handshake timeouts, the links' lives
	// (path.Options.Log, unless Path has its own) and, at debug level, the
	// details of what Apply skipped or failed at, which may quote the map:
	// keep it local. Nil discards them.
	Log *slog.Logger
	// Blobs returns a blob the map references, false while the node
	// doesn't have it (TP-017's store); the engine checks its size and
	// SHA-256 itself. Called with the engine locked: it must not call back
	// into the engine. Nil: no blobs, so geoip rules match nothing.
	Blobs func(netmap.BlobRef) ([]byte, bool)
	// StandIn, if set, returns the blob of a kind and name the node held
	// before (TP-017's Service.Latest), for a reference Blobs doesn't have
	// yet: rules keep using the previous list until its successor is
	// verified. What it returns is checked against the reference it
	// returns, which must have the kind and name asked for. Called with
	// the engine locked, like Blobs.
	StandIn func(kind netmap.BlobKind, name string) (netmap.BlobRef, []byte, bool)
	// Rules is the device's own rule choice (its local file), until
	// SetRules replaces it.
	Rules rules.Local
	// Forward lets the node be its space's exit when its section allows
	// egress: what the overlay device decrypts for destinations outside
	// the overlay goes to the TUN, for the network stack to forward and
	// NAT. Only where that stack does it safely: a server's worker, whose
	// namespace the supervisor's tables confine (TP-014). Off, the engine
	// writes only the node's own addresses to the TUN, whatever the
	// section says, as on a device.
	Forward bool
	// RouteTable, if set, enforces the rules in the OS routing table (a
	// device's route-table mode); the engine owns it once NewEngine
	// succeeds. Nil leaves the OS routing alone: servers' workers, tests,
	// and platforms where the OS takes the routes with the TUN.
	RouteTable RouteTable
	// DNS, if set, is the node's resolver: the engine tells it what to
	// serve after every Apply and rule change (see dnsConfig). Called
	// with the engine locked: it must not call back into the engine.
	DNS Resolver
	// TableFault, if set, is asked before the router takes each table,
	// with the engine locked: an error fails that table there, as a
	// router refusing it would. Tests only (a layout that fails where
	// the router keeps its table); nil otherwise.
	TableFault func() error
}

// Engine is one space's data plane on a node (docs/design/overlay.md "Data plane"): the
// TUN, the router, one WireGuard device per egress, and the path layer
// under them, configured from the node's section of the map.
//
//	TUN ──► router ──► WireGuard (per egress) ──► path.Bind ──► path.Node ──► links
//
// Every WireGuard device reads a router egress as its TUN and has a Bind of
// the engine's node as its only network: no socket, no listen port.
//
// The engine is in-process wiring only. Creating the TUN and the
// configurator, building the transport registry (with the socket Control),
// watching for new maps and calling Apply with each, and opening, serving
// and closing the listeners are the agent's (TP-011's agent.RunDataPlane).
type Engine struct {
	cfg     EngineConfig
	tunName string
	node    *path.Node
	router  *router.Router
	// assign lays peers out on devices (layout: chain exits on their own,
	// the rest on the overlay device); rules gives the router its rule
	// routes (ruleRoutes). Tests swap them.
	assign func(OverlayConfig) map[string][]devicePeer
	rules  func(egresses map[string]*router.Egress) []router.Route

	// serial orders Apply, SetRules, ReloadRules and Close; mu guards the
	// state, and is let go while the OS routing table changes (seconds,
	// at a country's size) so Status and Inbound don't wait for it.
	serial sync.Mutex
	// ctx ends with Close: what SetRules and ReloadRules do runs under it.
	ctx    context.Context
	cancel context.CancelFunc
	// interfaceWatched is closed when the interface's watcher has stopped
	// (nil without an Interface).
	interfaceWatched chan struct{}
	// linkEvents wakes followLinks when a link comes up or closes, traffic
	// moves to another link, or an Apply ran;
	// linksFollowed is closed once it has stopped.
	linkEvents    chan struct{}
	linksFollowed chan struct{}

	mu     sync.Mutex
	closed bool
	// devices keeps each peer key on one device; routes keeps the OS
	// table's direct routes shrinking before the router's table changes
	// and growing after.
	devices deviceSet
	routes  osRoutes
	inbound map[string]*transport.PeerTable
	links   map[string][]transport.PeerLink // last applied, by transport

	// section is the last section an Apply ran, which followLinks applies
	// again at a new MTU, and whole whether it applied whole: after one
	// that failed, followLinks only lowers the MTU. budgets are the links'
	// of the section applied last (LinkBudgets).
	section *netmap.Section
	whole   bool
	budgets LinkBudgets

	// What runs now, for the router table and Status.
	mtu      int
	ipv6Off  error
	local    []netip.Addr
	networks []netip.Prefix
	exit     bool // the section allows egress and cfg.Forward is set
	skipped  []Skip
	lastErr  Step
	// tracing is the Apply in progress, nil between them; lastApply the
	// last one's trace.
	tracing   *applyTrace
	lastApply *ApplyTrace
	// routedExit is whether the router's table forwards (Status.Exit).
	routedExit bool
	// ifc is the overlay interface's configuration in place (nil before
	// the first Apply that set it), which a link event re-applies;
	// ifcReapplies counts those that succeeded, ifcTiming paces them.
	ifc          *InterfaceConfig
	ifcReapplies uint64
	ifcTiming    interfaceTiming

	// Routing rules: the device's own choice, what the last section gave
	// them, the chains that can carry traffic, and the result.
	ownRules     rules.Local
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

	// Route-table mode: the links' endpoints.
	endpoints []netip.Addr
	// nodes are the other nodes' overlay addresses (nodesOf), for the
	// route table.
	nodes     []netip.Addr
	nameRules *rules.Names // the rules compiled for DNS names

	// What the resolver needs of the last section: the node's kind and
	// egress setting, and the overlay names.
	kind      netmap.NodeKind
	egress    bool
	spaceName string
	ownName   string
	peerNames map[netmap.NodeID]string
}

// NewEngine starts an engine. It carries nothing until the first Apply.
// On error the caller keeps the TUN, the Interface and the RouteTable and
// closes them.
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
	opts.Space = cfg.Space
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
	node, err := path.NewNode(path.NodeID(cfg.ID), opts)
	if err != nil {
		return nil, err
	}
	e := &Engine{
		cfg:       cfg,
		tunName:   name,
		node:      node,
		router:    router.New(cfg.TUN),
		inbound:   make(map[string]*transport.PeerTable),
		links:     make(map[string][]transport.PeerLink),
		ownRules:  cfg.Rules,
		geoipSets: make(map[[32]byte]*lists.Set),
		ifcTiming: defaultInterfaceTiming,

		linkEvents:    linkEvents,
		linksFollowed: make(chan struct{}),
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

// overlayOnly puts every peer on the overlay device, allowed its own
// addresses.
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

// Apply makes the engine carry the node's section s: the path layer's
// links and routes, the listeners' peer tables, the WireGuard peers (only
// what changed, so sessions survive; each chain's exit on a device of its
// own), the routing rules and the router's table, and the TUN's
// addresses and MTU. What the section holds that can't be used safely is
// skipped, entry by entry (Status.Skipped), never the whole section.
//
// A section of another node changes nothing. Otherwise revocation never
// waits: the path table, the listeners' tables and the removal of every
// peer (or peer address) the section no longer allows go first, even when
// the section can't run here (no usable IPv4 address, MTU) or a later
// step fails. After a failed step (named by
// Status.LastApplyError) the engine runs the earlier steps of the new
// section and the rest of the previous one; peers it added are those both
// allow. Applying the same section again, or a newer one, converges.
func (e *Engine) Apply(ctx context.Context, s netmap.Section) error {
	e.serial.Lock()
	defer e.serial.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return ErrEngineClosed
	}
	return e.applyLocked(ctx, s)
}

// applyLocked is Apply with the engine locked. The section is kept for
// followLinks even when it failed: re-applying an older one would bring
// back what the failed one revoked. After a failure followLinks only
// lowers the MTU (what the overlay sends past a link's budget is lost);
// raising waits for an Apply that applies whole.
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
	return err
}

// LastApply is the last Apply's trace; false before the first.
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

// apply carries s at overlay MTU mtu; 0 for mapMTU's.
func (e *Engine) apply(ctx context.Context, s netmap.Section, mtu int) (Step, error) {
	if s.Node.ID != e.cfg.ID {
		err := fmt.Errorf("dataplane: section of node %s, not %s", s.Node.ID, e.cfg.ID)
		e.tracing.mark(StepSection, err)
		return StepSection, err
	}
	e.kind, e.egress, e.spaceName, e.ownName = s.Node.Kind, s.Node.AllowEgress, s.SpaceName, s.Node.Name
	e.peerNames = make(map[netmap.NodeID]string, len(s.Peers))
	for _, p := range s.Peers {
		e.peerNames[p.ID] = p.Name
	}
	pc, in, oc, ocErr := e.configsOf(s, mtu)
	e.links = in.Links
	for name, table := range e.inbound {
		table.Set(in.Links[name])
	}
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
	return e.routes.around(ctx, e.ruleTable.Direct(), func() (Step, error) {
		e.overlay, e.paths = &oc, pc.Peers
		e.endpoints, e.nodes = endpointsOf(pc), nodesOf(s, oc)
		return e.carry(ctx, s.Node, oc)
	}, e.routeTableWant, e.tracing)
}

// configsOf is what s asks of the path layer, the listeners and the
// overlay at overlay MTU mtu (0: mapMTU's, and followLinks is woken to
// raise it later if the links allow more), and the overlay's error (the
// section can't run here); what they skip is recorded, and logged at debug
// level.
func (e *Engine) configsOf(s netmap.Section, mtu int) (PathConfig, InboundConfig, OverlayConfig, error) {
	pc := PathConfigFrom(s, e.cfg.Registry)
	in, b := AcceptedInbound(s, e.cfg.Registry, e.cfg.Space, e.cfg.LinkMTU)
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

// carry makes the devices, the TUN's interface and the router's table
// carry oc, the overlay of node's section, on e.paths: revocations first.
func (e *Engine) carry(ctx context.Context, node netmap.NodeSettings, oc OverlayConfig) (Step, error) {
	want := e.assign(oc)
	err := e.devices.remove(want, true, e.paths, e.setTable)
	e.tracing.mark(StepRemovals, err)
	if err != nil {
		return StepRemovals, err
	}
	if e.cfg.Interface != nil {
		ifc := InterfaceConfig{Name: e.tunName, Addrs: slices.Clone(oc.Addrs), MTU: oc.MTU, Up: true}
		err := e.cfg.Interface.Apply(ctx, ifc)
		e.tracing.mark(StepInterface, err)
		if err != nil {
			return StepInterface, fmt.Errorf("dataplane: overlay interface: %w", err)
		}
		e.ifc = &ifc
	}
	e.mtu, e.ipv6Off, e.local, e.networks = oc.MTU, oc.IPv6Off, oc.Local, oc.Networks
	e.exit = e.cfg.Forward && node.Kind == netmap.NodeServer && node.AllowEgress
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

// reflectLocal: macOS routes the utun's own address into the utun (see
// router.Table.ReflectLocal).
const reflectLocal = runtime.GOOS == "darwin"

// table is the router table for what runs now.
func (e *Engine) table() router.Table {
	// A device never forwards the OS's traffic: only its own addresses
	// may speak through it.
	t := router.Table{Overlay: e.networks, Local: e.local, ReflectLocal: reflectLocal, LocalSourcesOnly: e.kind == netmap.NodeDevice}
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
	// The space's devices and servers are the overlay device's peers;
	// a chain's exit device carries replies from its exit, never
	// traffic for this node to forward.
	if d := e.devices.get(OverlayDevice); e.exit && d != nil {
		t.Forward = []*router.Egress{d.egress}
	}
	return t
}

func (e *Engine) debug(msg string, args ...any) {
	if e.cfg.Log != nil {
		e.cfg.Log.Debug(msg, args...)
	}
}

// Serve runs the path layer on a listener of the named transport until the
// listener or the engine closes; see path.Node.Serve. Open the listener
// with Inbound(transportName) as its peers.
func (e *Engine) Serve(transportName string, l transport.Listener) error {
	return e.node.Serve(transportName, l)
}

// Inbound is the peer table for the engine's listeners of a transport:
// the links the node's section says to accept over it, kept current by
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

// Status is what the engine reports, for the local API and telemetry. It
// holds no network addresses but the overlay's, and nothing quoted from
// the map: what was skipped and what failed come from fixed vocabularies.
type Status struct {
	// ReadAt is when the status was read, before any of it: what is in it
	// is as of then or later. A reader grading ages in it (an initiation
	// pending past a deadline) measures them to ReadAt, never to a later
	// clock reading, which would add the time in between.
	ReadAt time.Time
	// MTU is the overlay's MTU; 0 before the first Apply that got that far.
	MTU int
	// IPv6 says whether the overlay carries IPv6, and IPv6Off why not.
	IPv6    bool
	IPv6Off IPv6Off
	Peers   []PeerStatus
	// Neighbors are the path layer's adjacent nodes and their links.
	Neighbors []path.NeighborStatus
	// Egresses are the router's egresses, one per WireGuard device.
	Egresses []router.EgressStatus
	// Skipped is what the last applied section held that the engine left
	// out, and why.
	Skipped []Skip
	// LastApplyError is the step the last Apply failed at, empty if it
	// succeeded.
	LastApplyError Step
	Router         router.Counters
	Path           path.Counters
	// Rules is how the routing rules are enforced.
	Rules RuleStatus
	// Exit says the node forwards its peers' internet traffic: its
	// section allows egress and EngineConfig.Forward is set.
	Exit bool
	// RouteTable is how the OS routing table enforces them.
	RouteTable RouteTableStatus
	// InterfaceReapplies counts successful re-applies of the overlay
	// interface's addresses and MTU after its link came up (most change
	// nothing).
	InterfaceReapplies uint64
}

// PeerStatus is one WireGuard peer.
type PeerStatus struct {
	ID        netmap.NodeID
	Device    string
	Addresses []netip.Addr
	// FirstHop is the hop the peer's packets leave through now; zero
	// before the first packet or without a path.
	FirstHop netmap.NodeID
	// Exit says the peer is the exit of a chain the routing rules use: it
	// has a device of its own (the internet is its allowed IPs).
	Exit          bool
	LastHandshake time.Time
	// HandshakePendingSince is when the first initiation to the peer
	// still unanswered was sent (wg.PeerStatus.HandshakePendingSince).
	HandshakePendingSince time.Time
	// FirstInitiationSinceLinkUp is when the first initiation to the peer
	// still unanswered and sent since its first hop's link came up went
	// out (wg.Device.FirstInitiationSince): zero while the first hop is
	// down, and while nothing was sent since it came up, whatever was
	// pending before.
	FirstInitiationSinceLinkUp time.Time
	RxBytes, TxBytes           uint64
}

// ExitHandshakeDeadline is how long a handshake initiation to an exit may
// go unanswered before health says so. WireGuard initiates again every
// RekeyTimeout (5 s) while it has data for the exit, so this is three
// initiations in a row unanswered: one lost packet doesn't flip health. A
// session that dies under traffic is noticed after about 30 s: WireGuard
// re-initiates once it has heard nothing back for 15 s (KeepaliveTimeout
// + RekeyTimeout), then this deadline runs. The age of the last
// handshake can't be the test: no persistent keepalive is set, so an idle
// exit's last handshake grows old on a healthy device.
const ExitHandshakeDeadline = 3 * wg.RekeyTimeout

// Status reports the engine's state.
func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.statusLocked()
}

// StatusAndLastApply is Status and LastApply in one read: the status as
// of the last Apply's end, or of whatever changed since.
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
	}
	linkUp := make(map[path.NodeID]time.Time, len(s.Neighbors))
	for _, n := range s.Neighbors {
		if n.Up {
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
				ID: p.ID, Device: name, Addresses: slices.Clone(p.Addresses), Exit: name == exitDevice(p.ID),
				LastHandshake: r.LastHandshake, HandshakePendingSince: r.HandshakePendingSince, RxBytes: r.RxBytes, TxBytes: r.TxBytes,
			}
			if hop, _, ok := d.wg.Bind().Current(path.NodeID(p.ID)); ok {
				ps.FirstHop = netmap.NodeID(hop)
				if up, ok := linkUp[hop]; ok {
					ps.FirstInitiationSinceLinkUp = d.wg.FirstInitiationSince(p.Key, up)
				}
			}
			s.Peers = append(s.Peers, ps)
		}
	}
	slices.SortFunc(s.Peers, func(a, b PeerStatus) int { return slices.Compare(a.ID[:], b.ID[:]) })
	return s
}

// TUNName is the overlay interface's name, as the OS gave it.
func (e *Engine) TUNName() string { return e.tunName }

// Close stops the engine: the WireGuard devices, the router and the TUN,
// the path layer, and the TUN's configuration.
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
	if e.cfg.Interface != nil {
		errs = append(errs, e.cfg.Interface.Close())
	}
	return errors.Join(errs...)
}
