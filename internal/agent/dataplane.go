package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"sync/atomic"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/tun"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

var ErrUnsupported = errors.New("agent: unsupported")

// DataPlane is one space's data plane on a node: a device's (DirectInbound), or
// a server's worker's (SharedInbound).
type DataPlane struct {
	Keys NodeKeys
	// Map is the map to start from, verified; the node's section in it
	// must open with Keys.
	Map *netmap.Map
	// Maps delivers envelopes of the same space, latest-wins; only one that
	// Map.Next takes is used. A taken map without a section for the node stops
	// the data plane until a later map has one again.
	Maps <-chan []byte
	// Allowed is what of each map the node runs.
	Allowed  Allowed
	Registry *transport.Registry
	Inbound  Inbound
	// Interface empty is tun.DefaultName. On macOS the kernel may pick the
	// name ("utun" is the next free utunN), so the data plane goes by the
	// TUN's own name once it exists.
	Interface      string
	LinkOptions    map[string]path.LinkOptions
	RedialInterval time.Duration
	// Log may get quotes of the map at debug level: keep it local (stderr and
	// the in-memory ring).
	Log *slog.Logger
	// StatusAttrs, if set, adds to the periodic debug status line.
	StatusAttrs func() []any
	// Forward makes the node its space's exit when its section allows egress:
	// set in a server's worker, whose namespace forwards and NATs, never on a
	// device.
	Forward bool
	// RouteTable enforces the rules in the OS routing table (a device). The
	// transports' sockets must then go around the TUN (TransportOptions.RoutesAll).
	RouteTable bool
	// RouteScope is what the route table takes into the TUN. With
	// RouteScopeLAN there is no leak guard, every name outside the space
	// resolves direct, and the direct upstreams' sockets aren't marked or bound.
	RouteScope routetable.RouteScope
	// Blobs, if set, holds and fetches the lists the map names. ServeBlobs (a
	// server's worker) also serves them, and holds the header's whole set to
	// pass on.
	Blobs      *blobs.Service
	ServeBlobs bool
	// DNS runs the node's resolver on its overlay addresses. With no
	// DNSUpstreams a device asks the resolvers the OS used before; a worker
	// never falls back to those (docs/design/routing.md "Upstreams").
	DNS          bool
	DNSUpstreams []netip.AddrPort
	// egressInterface: the server has an egress interface. A worker then dials the
	// endpoints the map has go by it, and marks its queries to its upstreams, for
	// the supervisor's container table to tell them from the interface's own packets.
	egressInterface bool

	// Namespace is what the data plane needs of its network namespace.
	Namespace WorkerHost
	// Device is a device's host adapters: required with RouteTable, nil in a
	// server's worker, which then never asks or points the OS's resolvers.
	// A map that makes a device a server, or a worker's node a device, stops
	// the data plane, as a removal does.
	Device *DeviceHost

	// conn is required. remember records each request before it is acted on
	// (nil: nothing).
	report   *report
	conn     *connection
	requests <-chan connectRequest
	remember func(connect bool)
	events   emitter
	// Rules and Transports are the device's own choice (DeviceSettings);
	// rulesRequests replace them while it runs.
	Rules         rules.Local
	Transports    transportChoices
	rulesRequests <-chan rulesRequest
	// dnsUpstreams delivers a later config's changed list, latest-wins (a
	// worker's; nil without one).
	dnsUpstreams <-chan []netip.AddrPort
	// killSwitch is nil in a worker. It is called at every change, every
	// re-apply period, and when killSwitchRequests asks after a toggle
	// changed (closing the channel it sent once done).
	killSwitch         func(ctx context.Context, v killSwitchView)
	localNetwork       func(netmap.Section) []netip.Prefix // Node.localNetwork; nil in a worker
	killSwitchRequests <-chan chan struct{}
	// dropKillSwitch and leaveHost are a Quit's (Node), before and after the
	// tunnel goes; nil in a worker, which gets none.
	dropKillSwitch func(context.Context) error
	leaveHost      func() error
	programUsers   *programUsers // nil: no transport is a program
	p2p            *p2pLinks     // nil: no p2p links

	tuning tuning
}

// tuning is the one place a data plane differs in tests: the timing they can't
// wait out and the port and addresses they can't bind. Production leaves it
// zero.
type tuning struct {
	// retryAfter is the delay before a failed start, Apply or listener is
	// retried (0: RetryAfter).
	path       path.Options
	retryAfter time.Duration
	// blobOptions are a worker's; MaxHeld is always blobs.ServerMaxHeldSize.
	blobOptions blobs.Options
	// dnsPort 0 is 53; dnsListen, if valid, is the one address the resolver
	// listens on and takes queries from.
	dnsPort   uint16
	dnsListen netip.Addr
	// exitDeadline 0 is dataplane.ExitHandshakeDeadline.
	exitDeadline time.Duration
	// tableFault makes a layout fail before the router takes the new table.
	tableFault func() error
}

// RetryAfter is the wait before a failed Apply, start or listener is retried; a
// server's apply waits a random 60% to 140% of it (serverSpaces.retryIn).
const RetryAfter = 5 * time.Second

const statusEvery = 30 * time.Second

// RunDataPlane runs a space's data plane until ctx ends (nil) or it can't start
// (an error). On return the TUN, its addresses and routes, the listeners and the
// path layer are gone.
func RunDataPlane(ctx context.Context, dp DataPlane) error {
	if dp.Interface == "" {
		dp.Interface = tun.DefaultName
	}
	if dp.tuning.retryAfter == 0 {
		dp.tuning.retryAfter = RetryAfter
	}
	if dp.tuning.exitDeadline == 0 {
		dp.tuning.exitDeadline = dataplane.ExitHandshakeDeadline
	}
	if dp.Log == nil {
		dp.Log = slog.New(slog.DiscardHandler)
	}
	if dp.conn == nil {
		return errors.New("agent: a data plane needs its connection")
	}
	if dp.RouteTable && dp.Device == nil {
		return errors.New("agent: a route table needs a device's host")
	}
	section, err := openSection(dp.Map, dp.Keys)
	if err != nil {
		return err
	}
	mode := ModeServer
	if dp.Device != nil {
		mode = ModeDevice
	}
	section, rejected := dp.Allowed.narrow(section)
	r := &runner{
		dp: dp, maps: dp.Maps, conn: dp.conn, guard: &dnsGuard{}, tun: dp.Interface,
		follow: mapFollower{
			log: dp.Log, keys: dp.Keys, report: dp.report, cur: dp.Map, section: section,
			removedMsg: "the data plane stops until a map includes it again",
			allowed:    dp.Allowed, rejected: rejected, mode: mode,
		},
	}
	if r.follow.check(); r.follow.mismatch {
		// Node.run waits these out (awaitSection) before it gets here.
		return fmt.Errorf("agent: %s mode runs no %s's section", mode, section.Node.Kind)
	}
	if dp.Blobs != nil {
		r.blobsChanged = dp.Blobs.Subscribe()
	}
	// The first map must run: a node that can't carry it shouldn't look
	// up. A shutdown meanwhile is no failure.
	if r.conn.state == ConnectionStarting {
		if err := r.start(ctx); err != nil {
			logRefused(r.dp.Log, r.conn.startFailed(false))
			r.publish()
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		logRefused(r.dp.Log, r.conn.started())
		r.tell(EventConnected)
	}
	defer r.shutdown()
	if dp.Blobs != nil {
		// Stopped before the data plane, whose TUN its sockets are on.
		bctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); dp.Blobs.Run(bctx) }()
		defer func() { cancel(); <-done }()
	}
	return r.loop(ctx)
}

// connectRequest's done must have room for the outcome.
type connectRequest struct {
	connect bool
	// quit: disconnect, then end the node (Node.Quit).
	quit bool
	done chan<- error
}

// rulesRequest changes a device's own rules, its route scope or, with relay,
// which of its transports are tried, if any. The goroutine that runs the device calls
// take once it has the request (a stopped node's caller calls it instead): take
// stores the choice and returns what the device now runs with, or fails having
// changed nothing. done must have room for take's error or what enforcing the choice
// said.
type rulesRequest struct {
	take  func() (DeviceSettings, error)
	relay netmap.NodeID
	done  chan<- error
}

type runner struct {
	dp     DataPlane
	maps   <-chan []byte
	follow mapFollower
	// conn is connected while engine is set.
	conn *connection
	// told are the events to tell once the report shows them (publish);
	// shown is the problems the report showed at the last publish.
	told  []EventKind
	shown struct{ dnsUnprotected, routeTableFailing bool }

	// All four are nil while stopped (routes also without a route table).
	engine    *dataplane.Engine
	listeners *listenerSet
	resolver  *dns.Server
	routes    *routeTable
	upstreams []netip.AddrPort
	learned   []firewall.LearnedWay // openP2PLinks
	// upstreamsUnknown is set while the OS's own resolvers couldn't be read
	// yet: the OS configuration tells them at its first good read, from its
	// own goroutine.
	upstreamsUnknown atomic.Bool
	// tun is the running TUN's name (Interface until one runs).
	tun string
	// systemCfg is the OS's resolver configuration while it should point at
	// the resolver; guard has why it doesn't.
	guard        *dnsGuard
	systemCfg    dns.SystemConfig
	dnsRetryAt   time.Time
	blobsChanged <-chan struct{}
	// retryAt is when to retry a failed Apply or start; zero is never.
	retryAt time.Time
	// rulesPending: laying out dp.Rules failed; the engine holds them, and
	// the retry's Apply lays them out.
	rulesPending bool
	// applyFailed is the last Apply's failure, so one repeating is warned of
	// once.
	applyFailed failedApply
}

type failedApply struct {
	version uint64
	step    dataplane.Step
}

// tunMTU is the overlay's, below its links' network MTU.
const tunMTU = 1420

// start fails with a *StartError, having undone what it set up, last first.
func (r *runner) start(ctx context.Context) error {
	r.guard.scope(r.dp.RouteScope)
	r.followLocalNetwork()
	var undo undoStack
	ports, err := r.openPorts(&undo)
	if err != nil {
		undo.run()
		// A crashed run's route table outlives its data plane, and would block
		// traffic meanwhile.
		if r.dp.RouteTable {
			r.dp.Device.clearNetwork(r.dp.Log)
		}
		return err
	}
	// The resolver is the runner's: engine.Close leaves it open.
	var resolver *dns.Server
	if r.dp.DNS {
		resolver = r.newResolver()
	}
	closeResolver := func() {
		if resolver != nil {
			_ = resolver.Close()
		}
	}
	engine, err := dataplane.NewEngine(r.engineConfig(ports, resolver))
	if err != nil {
		closeResolver()
		undo.run()
		return &StartError{Step: StepEngine, Err: err}
	}
	// The engine owns all openPorts opened now: its Close takes them down.
	undo = undoStack{func() { _ = engine.Close() }, closeResolver}
	// Before Apply brings links up: a busy one tells its far end's map version
	// once.
	r.runBlobs(engine)
	r.followP2P(engine)
	engine.SetMapVersion(r.follow.cur.Header().Version)
	if err := engine.Apply(ctx, r.dialed()); err != nil {
		step := engine.Status().LastApplyError
		r.followP2P(nil)
		undo.run()
		r.updateBlobs()
		return &StartError{Step: step, Err: fmt.Errorf("applying map version %d: %w", r.follow.cur.Header().Version, err)}
	}
	r.engine, r.resolver, r.routes = engine, resolver, ports.routes
	if r.resolver != nil && r.routes != nil {
		if err := r.routes.SetDirectUpstreams(ctx, r.upstreams); err != nil {
			r.dp.Log.Warn("DNS: keeping the direct upstreams reachable failed", "err", path.RedactError(err))
		}
	}
	r.openP2PLinks(ctx)
	r.pointSystem()
	r.listeners = newListenerSet(engine, r.dp.Log, r.dp.tuning.retryAfter)
	r.retryAt, r.rulesPending, r.applyFailed = time.Time{}, false, failedApply{}
	r.applied()
	return nil
}

// startPorts are what a start opens for its engine to own; a nil one is what the
// data plane runs without (ifc: tests; routes: off).
type startPorts struct {
	tun    wgtun.Device
	ifc    netcfg.Configurator
	routes *routeTable
}

// openPorts pushes each port's Close onto undo. It fails with a *StartError,
// never once the route table is open.
func (r *runner) openPorts(undo *undoStack) (startPorts, error) {
	var p startPorts
	ifc, err := r.dp.Namespace.NewConfigurator(netcfg.OwnerOverlay)
	if err != nil {
		return p, &StartError{Step: StepTUN, Err: err}
	}
	if ifc != nil {
		p.ifc = ifc
		undo.push(func() { _ = ifc.Close() })
	}
	dev, err := r.dp.Namespace.NewTUN(r.dp.Interface, tunMTU)
	if err != nil {
		return p, &StartError{Step: StepTUN, Err: err}
	}
	p.tun = dev
	undo.push(func() { _ = dev.Close() })
	if name, err := dev.Name(); err == nil && name != "" {
		r.tun = name
	}
	if r.dp.RouteTable {
		// None for the node addresses alone, whose device's IPv6 goes around
		// the tunnel.
		guard, stale := r.dp.Device.NewGuard(), routetable.Guard(nil)
		if r.dp.RouteScope == routetable.RouteScopeLAN {
			guard, stale = nil, guard
		}
		rt, err := r.dp.Device.NewRouteTable(r.dp.Log, guard)
		if err != nil {
			return p, &StartError{Step: dataplane.StepRouteTable, Err: err}
		}
		// A start that connects takes a crashed run's routing over without
		// clearing it, so its guard goes here, under the route table's owner
		// lock.
		if stale != nil {
			if err := stale.Close(); err != nil && !errors.Is(err, routetable.ErrGuardUnsupported) {
				r.dp.Log.Warn("removing a previous run's IPv6 leak guard failed", "err", err)
			}
		}
		routes := newRouteTable(rt, r.dp.RouteScope)
		r.dp.programUsers.follow(routes, r.dp.Log)
		p.routes = routes
		undo.push(func() { _ = routes.Close() })
	}
	return p, nil
}

// engineConfig sets only the ports there are: a nil adapter in a port would look
// set.
func (r *runner) engineConfig(p startPorts, resolver *dns.Server) dataplane.EngineConfig {
	cfg := dataplane.EngineConfig{
		ID:           r.dp.Keys.ID,
		Space:        transport.SpaceID(r.follow.cur.Header().SpaceID),
		WireGuardKey: r.dp.Keys.WireGuard,
		Registry:     r.dp.Registry,
		TUN:          p.tun,
		Path:         r.dp.tuning.path,
		Log:          r.dp.Log,
		Forward:      r.dp.Forward,
		Rules:        r.dp.Rules,
		TableFault:   r.dp.tuning.tableFault,

		EgressInterface: r.dp.egressInterface,
	}
	cfg.Path.Links, cfg.Path.RedialInterval = r.dp.LinkOptions, r.dp.RedialInterval
	if p.ifc != nil {
		cfg.Interface = overlayInterface{c: p.ifc, scope: r.dp.RouteScope}
	}
	if p.routes != nil {
		cfg.RouteTable = p.routes
	}
	if resolver != nil {
		cfg.DNS = dnsResolver{s: resolver, listen: r.dp.tuning.dnsListen, scope: r.dp.RouteScope}
	}
	if b := r.dp.Blobs; b != nil {
		cfg.Path.OnUp = b.AskAgain
		cfg.Path.OnVersion = func(from path.NodeID, version uint64) { b.MapVersionHeard(netmap.NodeID(from), version) }
		// The current map's lists once held, the previous version until then.
		cfg.Blobs = func(ref netmap.BlobRef) ([]byte, bool) { return b.Get(ref.SHA256) }
		cfg.StandIn = b.Latest
	}
	return cfg
}

// stop's callers move the connection (and take the map) first: the report gets
// the whole new state at once, with the engine gone before it closes, so a
// status read meanwhile is never a mix of before and after.
func (r *runner) stop() {
	if r.engine == nil {
		// Down with nothing running (a start that failed, a node removed
		// before it ran): what a crashed run left goes now.
		if r.dp.RouteTable {
			r.dp.Device.clearNetwork(r.dp.Log)
		}
		return
	}
	engine, listeners, resolver := r.engine, r.listeners, r.resolver
	r.engine, r.listeners, r.resolver, r.routes = nil, nil, nil, nil
	r.followP2P(nil)
	r.retryAt = time.Time{}
	r.publish()
	r.restoreSystem()
	if resolver != nil {
		_ = resolver.Close()
	}
	listeners.closeAll()
	if err := engine.Close(); err != nil {
		r.dp.Log.Warn("closing the data plane", "err", err)
	}
	listeners.wait()
}

func (r *runner) shutdown() {
	meantUp := !r.conn.stopped()
	if meantUp {
		logRefused(r.dp.Log, r.conn.disconnect())
	}
	r.stop()
	// A stop is no deliberate disconnect: the kill switch is left as a
	// crash would leave it, narrowed to the down shape (an update that
	// fails to start leaks nothing). The node's context is done.
	ctx, cancel := context.WithTimeout(context.Background(), killSwitchStopTimeout)
	defer cancel()
	r.keepKillSwitch(ctx, meantUp, true)
	r.publish()
}

func (r *runner) enforceKillSwitch(ctx context.Context, due bool) {
	if r.dp.killSwitch != nil {
		r.followLocalNetwork()
		r.keepKillSwitch(ctx, !r.conn.stopped(), due)
	}
}

// followLocalNetwork lays the rules out again when the local network's subnets changed: the
// toggle, or the device on another network.
func (r *runner) followLocalNetwork() {
	if r.dp.localNetwork == nil {
		return
	}
	lan := r.dp.localNetwork(r.follow.section)
	if slices.Equal(lan, r.dp.Rules.LocalNetwork) {
		return
	}
	r.dp.Rules.LocalNetwork = lan
	if r.engine != nil {
		_ = r.layOutRules() // logged, retried and in the status
	}
}

func (r *runner) keepKillSwitch(ctx context.Context, meantUp, due bool) {
	if r.dp.killSwitch == nil {
		return
	}
	v := killSwitchView{meantUp: meantUp, tun: r.tun, localNetwork: r.dp.Rules.LocalNetwork, due: due}
	if !r.follow.out() {
		v.endpoints = dataplane.DialedEndpoints(r.follow.section, r.dp.Registry, false)
	}
	if r.engine != nil && r.routes != nil {
		if e, ok := r.routes.exempt(); ok {
			v.connected, v.learned = &e, r.learned
		}
	}
	r.dp.killSwitch(ctx, v)
}

func (r *runner) dialed() netmap.Section { return r.dp.Transports.dialed(r.follow.section) }

func (r *runner) followP2P(engine *dataplane.Engine) {
	r.dp.p2p.follow(r.follow.cur.Header().SpaceID, r.dialed(), r.dp.Registry, engine, r.dp.Blobs)
}

// openP2PLinks puts in place what a Mac's p2p links may send to, those outside the
// space included, and takes away what they gave back.
func (r *runner) openP2PLinks(ctx context.Context) {
	if r.dp.p2p.changed() == nil {
		return
	}
	ways, placed := r.dp.p2p.opened.now()
	defer placed()
	ways = append(r.dp.p2p.outsideWays(), ways...)
	r.learned = ways
	if r.routes != nil {
		var addrs []netip.Addr
		for _, w := range ways {
			addrs = append(addrs, w.To.Addr())
		}
		if err := r.routes.SetLearned(ctx, addrs); err != nil {
			r.dp.Log.Warn("routes to a p2p link failed", "err", path.RedactError(err))
		}
	}
	r.enforceKillSwitch(ctx, false)
}

func (r *runner) loop(ctx context.Context) error {
	retry := time.NewTimer(time.Hour)
	retry.Stop()
	defer retry.Stop()
	status := time.NewTicker(statusEvery)
	defer status.Stop()
	every := killSwitchReapply
	if r.dp.Device != nil {
		every = r.dp.Device.reapplyEvery()
	}
	reapply := time.NewTicker(every)
	defer reapply.Stop()
	for {
		if r.engine != nil {
			r.engine.DropExpired()
		}
		var ended <-chan struct{}
		if r.listeners != nil {
			r.listeners.reconcile(ctx, append(r.dp.Inbound.Listeners(r.follow.section), r.dp.p2p.listener(r.follow.section, r.dp.Registry)...))
			ended = r.listeners.ended
		}
		var networkChanged <-chan struct{}
		if r.routes != nil {
			networkChanged = r.routes.rt.Changed()
		}
		r.enforceKillSwitch(ctx, false)
		r.publish()
		if at, ok := r.nextRetry(); ok {
			retry.Reset(time.Until(at))
		} else {
			retry.Stop()
		}
		select {
		case <-ctx.Done():
			return nil
		case env, ok := <-r.maps:
			if !ok {
				r.maps = nil // no more maps: run on this one
				continue
			}
			r.next(ctx, env)
		case <-r.dp.Inbound.Changed():
		case <-r.dp.p2p.changed():
			r.openP2PLinks(ctx)
		case <-ended:
		case <-retry.C:
			r.retry(ctx)
		case <-r.blobsChanged:
			r.reloadRules()
		case <-status.C:
			r.logStatus()
		case <-reapply.C:
		case <-networkChanged:
		case done := <-r.dp.killSwitchRequests:
			r.enforceKillSwitch(ctx, true)
			r.publish()
			close(done)
		case req := <-r.dp.requests:
			if r.request(ctx, req) {
				return nil
			}
		case ups := <-r.dp.dnsUpstreams:
			r.setUpstreams(ups)
		case req := <-r.dp.rulesRequests:
			req.done <- r.takeRules(ctx, req)
		}
	}
}

// takeRules stores the choice first: a store that fails changes nothing. The kill
// switch follows the split tunnel (the crash posture) before the reply.
func (r *runner) takeRules(ctx context.Context, req rulesRequest) error {
	s, err := req.take()
	if err != nil {
		return err
	}
	s.Rules.LocalNetwork = r.dp.Rules.LocalNetwork
	r.dp.Rules, r.dp.Transports = s.Rules, s.Transports
	switch {
	case s.RouteScope != r.dp.RouteScope:
		err = r.changeScope(ctx, s.RouteScope)
	case r.engine == nil:
	case req.relay != (netmap.NodeID{}):
		r.apply(ctx, req.relay) // logged, retried and in the status
	default:
		r.dp.report.set(func(p *report) { p.switching = choiceOf(s.Rules) })
		err = r.layOutRules()
	}
	// layoutFailed goes with the choice: publish would leave a moment
	// showing this one with the previous one's layout failure.
	r.dp.report.set(func(p *report) {
		p.take(s)
		p.switching, p.layoutFailed = ruleChoice{}, r.rulesPending
	})
	r.enforceKillSwitch(ctx, false)
	r.publish()
	return err
}

// changeScope brings a data plane that is meant up down and up again. The kill
// switch, whatever its toggle, refuses everything meanwhile: with the tunnel's
// routes gone, traffic for the space's machines too would leave in the clear.
// After a start that fails it is as meant for the new scope.
func (r *runner) changeScope(ctx context.Context, scope routetable.RouteScope) error {
	if r.conn.stopped() || r.follow.out() {
		r.dp.RouteScope = scope
		return nil
	}
	if r.dp.killSwitch != nil {
		r.dp.killSwitch(ctx, killSwitchView{changing: true, due: true, endpoints: dataplane.DialedEndpoints(r.follow.section, r.dp.Registry, false), localNetwork: r.dp.localNetwork(r.follow.section)})
	}
	if err := r.conn.resume(); err != nil {
		logRefused(r.dp.Log, err)
		return err
	}
	r.stop()
	r.updateBlobs()
	r.dp.RouteScope = scope
	return r.startResumed(ctx)
}

// layOutRules leaves a failure to the next Apply, which lays out the rules the
// engine kept. An unavailable split tunnel is no failure here: it is enforced failing
// closed.
func (r *runner) layOutRules() error {
	err := r.engine.SetRules(r.dp.Rules)
	st := r.engine.Status()
	if err == nil || errors.Is(err, rules.ErrSplitTunnelUnavailable) {
		switch {
		case st.LastApplyError != "" && !r.retryAt.IsZero():
			// An Apply failed too, and SetRules runs none of its steps, so it
			// stays failed until its retry succeeds; that retry comes now, as
			// what failed may have cleared.
			r.retryAt = time.Now()
		case r.rulesPending:
			r.retryAt = time.Time{}
		}
		r.rulesPending = false
		return err
	}
	r.rulesPending = true
	r.retryAt = time.Now().Add(r.dp.tuning.retryAfter)
	r.dp.Log.Warn("laying out the rules failed, retrying", "split_tunnel", r.dp.Rules.SplitTunnel, "in", r.dp.tuning.retryAfter, "err", path.RedactError(err))
	if routedChoice(st.Rules) == choiceOf(r.dp.Rules) {
		return fmt.Errorf("%w: %w", ErrSplitTunnelIncomplete, err)
	}
	return fmt.Errorf("%w: %w", ErrSplitTunnelNotEnforced, err)
}

// publish updates the device's report, then tells the events that state shows:
// those queued, then the problems the report didn't show before.
func (r *runner) publish() {
	n := 0
	if r.listeners != nil {
		n = len(r.listeners.serving)
	}
	links := r.follow.section.Links
	noEndpoint := len(links) > 0 && !slices.ContainsFunc(links, func(l netmap.Link) bool { return len(l.Endpoints) > 0 })
	r.dp.report.set(func(p *report) {
		p.section = r.follow.section
		p.engine, p.version, p.removed, p.retrying, p.listeners, p.conn, p.dns =
			r.engine, r.follow.cur.Header().Version, r.follow.removed, !r.retryAt.IsZero(), n, r.conn.state, r.guard.problem
		p.mismatch, p.rejected, p.noEndpoint, p.layoutFailed = r.follow.mismatch, r.follow.rejectedParts(), noEndpoint, r.rulesPending
		p.dnsNoUpstream = r.noUpstream()
		p.exitDeadline = r.dp.tuning.exitDeadline
	})
	// Read here because both change on their own: the route table recovers and
	// fails again, the OS's resolver configuration may change what it says.
	dnsUnprotected := r.engine != nil && dns.Unprotected(r.guard.problem())
	routeTableFailing := r.routes != nil && r.routes.Status().Error != ""
	if dnsUnprotected && !r.shown.dnsUnprotected {
		r.tell(EventDNSUnprotected)
	}
	if routeTableFailing && !r.shown.routeTableFailing {
		r.tell(EventRouteTableNotEnforced)
	}
	r.shown.dnsUnprotected, r.shown.routeTableFailing = dnsUnprotected, routeTableFailing
	told := r.told
	r.told = nil
	for _, kind := range told {
		r.dp.events.emit(kind, r.follow.cur.Header().Version)
	}
}

// tell queues kind for publish.
func (r *runner) tell(kind EventKind) { r.told = append(r.told, kind) }

func (r *runner) request(ctx context.Context, req connectRequest) (quit bool) {
	if req.quit {
		if err := r.dp.dropKillSwitch(ctx); err != nil {
			r.enforceKillSwitch(ctx, false)
			r.publish()
			req.done <- err
			return false
		}
	}
	if r.dp.remember != nil {
		r.dp.remember(req.connect)
	}
	err := r.connect(ctx, req.connect)
	// The kill switch follows before the reply, which carries the status:
	// a reply ahead of it would show the switch from before the change.
	r.enforceKillSwitch(ctx, false)
	r.publish()
	if req.quit && err == nil {
		err = r.dp.leaveHost()
		quit = err == nil
	}
	req.done <- err
	return quit
}

func (r *runner) connect(ctx context.Context, connect bool) error {
	switch {
	case !connect && !r.conn.stopped():
		if err := r.conn.disconnect(); err != nil {
			logRefused(r.dp.Log, err)
			return err
		}
		r.stop()
		r.retryAt = time.Time{}
		r.updateBlobs()
		r.dp.Log.Info("tunnel stopped")
	case connect && (r.conn.stopped() || r.conn.state == ConnectionRetrying):
		retry := !r.conn.stopped()
		if err := r.conn.connect(!r.follow.out()); err != nil {
			logRefused(r.dp.Log, err)
			return err
		}
		if r.conn.state == ConnectionRemoved {
			if r.follow.mismatch {
				r.dp.Log.Warn("connecting once the map makes this node a device; " + modeMismatchMsg)
			} else {
				r.dp.Log.Info("connecting once a map includes this node")
			}
			break
		}
		if err := r.start(ctx); err != nil {
			logRefused(r.dp.Log, r.conn.startFailed(retry))
			if r.conn.stopped() && r.dp.remember != nil {
				// The device is down: that is what a restart in this boot comes
				// back to.
				r.dp.remember(false)
			}
			if retry {
				r.retryAt = time.Now().Add(r.dp.tuning.retryAfter)
			}
			r.dp.Log.Warn("connecting failed", "version", r.follow.cur.Header().Version, "err", err)
			return err
		}
		logRefused(r.dp.Log, r.conn.started())
		r.tell(EventConnected)
		r.dp.Log.Info("tunnel running")
	}
	if connect && r.conn.state == ConnectionRunning {
		if err := r.guard.problem(); dns.Unprotected(err) {
			return fmt.Errorf("%w: %w", ErrDNSUnprotected, err)
		}
	}
	return nil
}

func (r *runner) nextRetry() (time.Time, bool) {
	at, ok := r.retryAt, !r.retryAt.IsZero()
	if d := r.dnsRetryAt; !d.IsZero() && (!ok || d.Before(at)) {
		at, ok = d, true
	}
	if r.listeners != nil {
		if l, lok := r.listeners.nextRetry(); lok && (!ok || l.Before(at)) {
			at, ok = l, true
		}
	}
	return at, ok
}

// retry leaves listeners to reconcile.
func (r *runner) retry(ctx context.Context) {
	if d := r.dnsRetryAt; !d.IsZero() && !time.Now().Before(d) {
		r.dnsRetryAt = time.Time{}
		if r.engine != nil {
			r.pointSystem()
		}
	}
	if r.retryAt.IsZero() || time.Now().Before(r.retryAt) {
		return
	}
	switch r.conn.state {
	case ConnectionRetrying:
		r.tryStart(ctx)
	case ConnectionRunning:
		r.apply(ctx, netmap.NodeID{})
	}
}

func (r *runner) next(ctx context.Context, envelope []byte) {
	taken, removed, back := r.follow.take(envelope)
	if !taken {
		return
	}
	if back {
		r.follow.sayBack()
		r.tell(EventBackInSpace)
	}
	if removed {
		r.tell(EventRemovedFromSpace)
	}
	if r.follow.out() {
		logRefused(r.dp.Log, r.conn.remove())
		r.stop()
		r.retryAt = time.Time{}
		r.updateBlobs()
		return
	}
	switch r.conn.state {
	case ConnectionRemoved, ConnectionRetrying:
		r.tryStart(ctx)
	case ConnectionRunning:
		r.apply(ctx, netmap.NodeID{})
	}
}

// tryStart starts the data plane when nobody asked: back in its space, or a
// retry.
func (r *runner) tryStart(ctx context.Context) {
	if err := r.conn.resume(); err != nil {
		logRefused(r.dp.Log, err)
		return
	}
	_ = r.startResumed(ctx) // logged, retried and in the status
}

func (r *runner) startResumed(ctx context.Context) error {
	if err := r.start(ctx); err != nil {
		logRefused(r.dp.Log, r.conn.startFailed(true))
		r.retryAt = time.Now().Add(r.dp.tuning.retryAfter)
		r.dp.Log.Warn("starting the data plane failed, retrying", "version", r.follow.cur.Header().Version, "in", r.dp.tuning.retryAfter, "err", path.RedactError(err))
		return err
	}
	logRefused(r.dp.Log, r.conn.started())
	r.tell(EventConnected)
	return nil
}

// A successful Apply also lays out rules whose layout failed (rulesPending). picked
// is the relay whose transports were just picked, if any were.
func (r *runner) apply(ctx context.Context, picked netmap.NodeID) {
	r.followP2P(r.engine)
	if err := r.engine.ApplyPicked(ctx, r.dialed(), picked); err != nil {
		r.retryAt = time.Now().Add(r.dp.tuning.retryAfter)
		failed := failedApply{version: r.follow.cur.Header().Version, step: r.engine.Status().LastApplyError}
		level := slog.LevelWarn
		if failed == r.applyFailed {
			level = slog.LevelDebug // the same failure, retried every RetryAfter
		}
		r.applyFailed = failed
		r.dp.Log.Log(ctx, level, "applying the map failed, retrying", "version", failed.version,
			"step", failed.step, "in", r.dp.tuning.retryAfter, "err", path.RedactError(err))
		return
	}
	r.applyFailed = failedApply{}
	if r.rulesPending {
		r.rulesPending = false
		r.dp.Log.Info("rules laid out", "split_tunnel", r.dp.Rules.SplitTunnel)
	}
	r.retryAt = time.Time{}
	r.openP2PLinks(ctx)
	r.pointSystem()
	r.applied()
}

func (r *runner) reloadRules() {
	if r.engine == nil {
		return
	}
	if err := r.engine.ReloadRules(); err != nil && !errors.Is(err, rules.ErrSplitTunnelUnavailable) {
		r.dp.Log.Warn("recompiling the rules with new lists", "err", err)
	}
}

func (r *runner) updateBlobs() {
	if r.dp.Blobs == nil {
		return
	}
	if r.engine == nil && r.follow.out() {
		r.dp.Blobs.Update(blobs.Plan{}) // the space's lists are no use now
		return
	}
	if r.engine == nil {
		// Down (disconnected, or a start to retry): the lists stay, on
		// disk too, but nothing is fetched or served.
		p := blobs.PlanFrom(r.follow.cur.Header().Blobs, r.follow.section, false, r.tun, r.dp.ServeBlobs)
		r.dp.Blobs.Update(blobs.Plan{Want: p.Want})
		return
	}
	r.runBlobs(r.engine)
}

func (r *runner) runBlobs(engine *dataplane.Engine) {
	if r.dp.Blobs == nil {
		return
	}
	p := blobs.PlanFrom(r.follow.cur.Header().Blobs, r.dialed(), engine.Status().IPv6, r.tun, r.dp.ServeBlobs)
	p.Map = r.follow.cur
	if r.dp.ServeBlobs {
		p.Waiting = engine.Waiting
	} else if answersP2P(r.follow.section) {
		p.Listen = p.Local
	}
	r.dp.Blobs.Update(p)
}

func (r *runner) applied() {
	r.updateBlobs()
	// Told once the plan has the map: the neighbors may ask for it.
	r.engine.SetMapVersion(r.follow.cur.Header().Version)
	st := r.engine.Status()
	attrs := []any{"version", r.follow.cur.Header().Version, "node", r.dp.Keys.ID, "ipv4", r.follow.section.Node.IPv4,
		"mtu", st.MTU, "peers", len(st.Peers), "skipped", len(st.Skipped)}
	if st.IPv6 {
		attrs = append(attrs, "ipv6", r.follow.section.Node.IPv6)
	} else {
		attrs = append(attrs, "ipv6_off", st.IPv6Off)
	}
	if n := r.follow.section.Node; n.Kind == netmap.NodeServer {
		attrs = append(attrs, serverSettings(n)...)
		attrs = append(attrs, "exit", onOff(st.Exit))
	}
	if st.RouteTable.Enforced {
		attrs = append(attrs, "route_table_routes", st.RouteTable.Routes)
	}
	r.dp.Log.Info("map applied", attrs...)
}

func serverSettings(n netmap.NodeSettings) []any {
	return []any{"ingress", onOff(n.AllowIngress), "relay", onOff(n.AllowRelay), "egress", onOff(n.AllowEgress)}
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func (r *runner) logStatus() {
	if r.engine == nil || !r.dp.Log.Enabled(context.Background(), slog.LevelDebug) {
		return
	}
	st := r.engine.Status()
	handshaken, up := 0, 0
	for _, p := range st.Peers {
		if !p.LastHandshake.IsZero() {
			handshaken++
		}
	}
	for _, n := range st.Neighbors {
		for _, l := range n.Links {
			if l.Up {
				up++
			}
		}
	}
	attrs := []any{"version", r.follow.cur.Header().Version, "peers", len(st.Peers), "handshaken", handshaken,
		"neighbors", len(st.Neighbors), "links_up", up, "listeners", len(r.listeners.serving),
		"no_path", st.Path.NoPath, "no_route", st.Router.NoRoute}
	if r.resolver != nil {
		attrs = append(attrs, "dns", r.resolver.Counters())
	}
	if r.dp.Blobs != nil {
		b := r.dp.Blobs.Status()
		attrs = append(attrs, "blobs_wanted", b.Wanted, "blobs_held", b.Held, "blobs_rejected", b.Rejected+b.StoreRejected)
	}
	if r.dp.StatusAttrs != nil {
		attrs = append(attrs, r.dp.StatusAttrs()...)
	}
	r.dp.Log.Debug("status", attrs...)
}

type listenerSet struct {
	peers      func(transport string) transport.Peers
	serve      func(transport string, l transport.Listener) error
	log        *slog.Logger
	retryAfter time.Duration
	// ended is signalled when a listener's Serve returned on its own.
	ended   chan struct{}
	serving map[string]*served
	// retryAt has the listeners that failed to open or stopped on their own.
	retryAt map[string]time.Time
}

type served struct {
	l      transport.Listener
	closed atomic.Bool // by the set
	// failed is set, before done closes, when Serve ended on its own.
	failed bool
	done   chan struct{}
}

func newListenerSet(engine *dataplane.Engine, log *slog.Logger, retryAfter time.Duration) *listenerSet {
	return &listenerSet{
		peers: engine.Inbound, serve: engine.Serve, log: log, retryAfter: retryAfter,
		ended: make(chan struct{}, 1), serving: map[string]*served{}, retryAt: map[string]time.Time{},
	}
}

func (ls *listenerSet) reconcile(ctx context.Context, want []Listener) {
	now := time.Now()
	keep := make(map[string]bool, len(want))
	for _, l := range want {
		keep[l.Key] = true
	}
	for key, s := range ls.serving {
		if isClosed(s.done) {
			delete(ls.serving, key)
			if s.failed {
				ls.retryAt[key] = now.Add(ls.retryAfter)
			}
			continue
		}
		if !keep[key] {
			s.closed.Store(true)
			_ = s.l.Close()
			<-s.done
			delete(ls.serving, key)
			ls.log.Info("listener closed", "listener", key)
		}
	}
	for key := range ls.retryAt {
		if !keep[key] {
			delete(ls.retryAt, key)
		}
	}
	for _, l := range want {
		if ls.serving[l.Key] != nil || isClosed(l.Done) {
			continue
		}
		if at, ok := ls.retryAt[l.Key]; ok && now.Before(at) {
			continue
		}
		lst, err := l.Open(ctx, ls.peers(l.Transport))
		if err != nil {
			ls.retryAt[l.Key] = now.Add(ls.retryAfter)
			ls.log.Warn("opening a listener failed, retrying", "listener", l.Key, "in", ls.retryAfter, "err", err)
			continue
		}
		delete(ls.retryAt, l.Key)
		s := &served{l: lst, done: make(chan struct{})}
		ls.serving[l.Key] = s
		ls.log.Info("listening", "listener", l.Key, "address", lst.Addr())
		go func() {
			err := ls.serve(l.Transport, lst)
			// Decide, then mark done, then signal: reconcile sees a stopped
			// listener only once done is closed.
			s.failed = !s.closed.Load() && !isClosed(l.Done)
			if s.failed {
				ls.log.Warn("listener stopped, reopening", "listener", l.Key, "in", ls.retryAfter, "err", err)
			}
			close(s.done)
			if s.failed {
				select {
				case ls.ended <- struct{}{}:
				default:
				}
			}
		}()
	}
}

func (ls *listenerSet) nextRetry() (time.Time, bool) {
	var at time.Time
	for _, t := range ls.retryAt {
		if at.IsZero() || t.Before(at) {
			at = t
		}
	}
	return at, !at.IsZero()
}

func isClosed(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (ls *listenerSet) closeAll() {
	for _, s := range ls.serving {
		s.closed.Store(true)
		_ = s.l.Close()
	}
}

// wait must follow the engine's Close, which ends every Serve.
func (ls *listenerSet) wait() {
	for key, s := range ls.serving {
		<-s.done
		delete(ls.serving, key)
	}
}
