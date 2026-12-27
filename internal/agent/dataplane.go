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

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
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
	// Maps delivers envelopes of the same space, latest-wins.
	Maps     <-chan []byte
	Registry *transport.Registry
	Inbound  Inbound
	// Interface empty is tun.DefaultName. On macOS the kernel may pick the
	// name ("utun" is the next free utunN), so the data plane goes by the
	// TUN's own name once it exists.
	Interface  string
	LossRedial map[string]path.LossRedial
	// Defaults are config.json's, for a data plane with no member.
	Defaults domain.Choices
	// Log may get quotes of the map at debug level: keep it local (stderr and
	// the in-memory ring).
	Log *slog.Logger
	// StatusAttrs, if set, adds to the periodic debug status line.
	StatusAttrs func() []any
	// RouteTable enforces the rules in the OS routing table (a device). The
	// transports' sockets must then go around the TUN (TransportOptions.RoutesAll).
	RouteTable bool
	// Blobs, if set, holds and fetches the lists the map names. ServeBlobs (a
	// server's worker) also serves them, and holds the header's whole set to
	// pass on.
	Blobs      *blobs.Service
	ServeBlobs bool
	// DNS runs the node's resolver on its overlay addresses. DNSUpstreams are a
	// worker's: with none it never falls back to the OS's (docs/design/routing.md
	// "Upstreams").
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
	Device *DeviceHost

	// membership and conn are required.
	report     *report
	membership *domain.Membership
	conn       *domain.Connection
	// turns are the member's requests; nil in a worker.
	turns  <-chan turn
	events emitter
	// dnsUpstreams delivers a later config's changed list, latest-wins (a
	// worker's; nil without one).
	dnsUpstreams <-chan []netip.AddrPort
	// killSwitch, dropKillSwitch and localNetwork are the Node's; nil in a worker.
	killSwitch     func(ctx context.Context, v killSwitchView) error
	dropKillSwitch func(context.Context) error
	localNetwork   func(netmap.Section) []netip.Prefix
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

// RunDataPlane runs a space's data plane, with no member to ask anything of it, until ctx
// ends (nil) or it can't start (an error). On return the TUN, its addresses and routes,
// the listeners and the path layer are gone.
func RunDataPlane(ctx context.Context, dp DataPlane) error {
	r := &runner{}
	if err := r.init(dp); err != nil {
		return err
	}
	if dp.membership.Out() {
		return errors.New("agent: a data plane can't start on a map with no section that the node runs")
	}
	return r.run(ctx)
}

// init is a device's too, whose commands are the Node's.
func (r *runner) init(dp DataPlane) error {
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
	if dp.conn == nil || dp.membership == nil {
		return errors.New("agent: a data plane needs its connection and membership")
	}
	if dp.RouteTable && dp.Device == nil {
		return errors.New("agent: a route table needs a device's host")
	}
	r.dp, r.maps, r.membership, r.conn, r.guard, r.tun = dp, dp.Maps, dp.membership, dp.conn, &dnsGuard{}, dp.Interface
	if dp.Blobs != nil {
		r.blobsChanged = dp.Blobs.Subscribe()
	}
	if r.commands == nil {
		r.commands = &usecases.DeviceCommands{
			MapCommands: usecases.MapCommands{Member: dp.membership, Conn: dp.conn, SettingsQuery: usecases.SettingsQuery{Defaults: dp.Defaults}, Report: dp.report, Log: dp.Log},
			Plane:       r, KillSwitch: r, View: r,
		}
		r.commands.TakeDefaults()
	}
	r.Use(r.commands.Settings())
	return nil
}

func (r *runner) run(ctx context.Context) error {
	if err := r.commands.Begin(ctx); err != nil {
		if ctx.Err() != nil {
			return nil // a shutdown meanwhile is no failure
		}
		return err
	}
	defer r.commands.End(killSwitchStopTimeout)
	if r.dp.Blobs != nil {
		// Stopped before the data plane, whose TUN its sockets are on.
		bctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); r.dp.Blobs.Run(bctx) }()
		defer func() { cancel(); <-done }()
	}
	return r.loop(ctx)
}

// runner is the use cases' data plane, kill switch and view.
type runner struct {
	commands *usecases.DeviceCommands
	dp       DataPlane
	// settings are what Use was last given, but localNetwork, which is Follow's.
	settings   domain.Settings
	maps       <-chan []byte
	membership *domain.Membership
	// conn is running while engine is set.
	conn *domain.Connection
	// shown is the problems the report showed at the last publish.
	shown struct{ dnsUnprotected, routeTableFailing bool }

	// All four are nil while stopped (routes also without a route table).
	engine    *dataplane.Engine
	listeners *listenerSet
	resolver  *dns.Server
	routes    *routeTable
	upstreams []netip.AddrPort
	// asksOSResolvers: the resolver's upstreams are the OS's own resolvers.
	asksOSResolvers bool
	learned         []firewall.LearnedWay // openP2PLinks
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
	// rulesPending: laying out the rules failed; the engine holds them, and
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

// Start fails with a *StartError, having undone what it set up, last first. It is retried
// after RetryAfter if the connection has it so.
func (r *runner) Start(ctx context.Context, up func()) error {
	err := r.start(ctx, up)
	if err != nil {
		r.retryAt = time.Now().Add(r.dp.tuning.retryAfter)
		r.dp.Log.Warn("starting the data plane failed", "version", r.membership.Map().Header().Version, "err", path.RedactError(err))
	}
	return err
}

func (r *runner) start(ctx context.Context, up func()) error {
	r.guard.setMode(r.mode())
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
	cfg := r.engineConfig(ports, resolver)
	cfg.Space, cfg.ClosedOff = transport.SpaceID(r.membership.Map().Header().SpaceID), r.membership.ClosedOff()
	engine, err := dataplane.NewEngine(cfg)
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
	engine.SetMapVersion(r.membership.Map().Header().Version)
	if err := engine.Apply(ctx, r.dialed()); err != nil {
		step := engine.Status().LastApplyError
		r.followP2P(nil)
		undo.run()
		r.updateBlobs()
		return &StartError{Step: step, Err: fmt.Errorf("applying map version %d: %w", r.membership.Map().Header().Version, err)}
	}
	r.engine, r.resolver, r.routes = engine, resolver, ports.routes
	up()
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
		if r.mode() == routetable.ModeLAN {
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
		routes := newRouteTable(rt, r.mode())
		r.dp.programUsers.follow(routes, r.dp.Log)
		p.routes = routes
		undo.push(func() { _ = routes.Close() })
	}
	return p, nil
}

// engineConfig sets only the ports there are: a nil adapter in a port would look
// set. The space, and whether the node runs closed off, are the caller's to add.
func (r *runner) engineConfig(p startPorts, resolver *dns.Server) dataplane.EngineConfig {
	cfg := dataplane.EngineConfig{
		ID:           r.dp.Keys.ID,
		WireGuardKey: r.dp.Keys.WireGuard,
		Registry:     r.dp.Registry,
		TUN:          p.tun,
		Path:         r.dp.tuning.path,
		Log:          r.dp.Log,
		Rules:        r.settings.Rules,
		TableFault:   r.dp.tuning.tableFault,

		EgressInterface: r.dp.egressInterface,
	}
	cfg.Path.Links, cfg.Path.RedialInterval = linkOptions(r.dp.LossRedial, r.settings.Links), r.settings.RedialInterval
	if p.ifc != nil {
		cfg.Interface = overlayInterface{c: p.ifc, mode: r.mode()}
	}
	if p.routes != nil {
		cfg.RouteTable = p.routes
	}
	if resolver != nil {
		cfg.DNS = dnsResolver{s: resolver, listen: r.dp.tuning.dnsListen, mode: r.mode()}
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

func (r *runner) Stop() {
	r.stop()
	r.retryAt = time.Time{}
	r.updateBlobs()
}

// stop's callers move the connection (and take the map) first: the report gets
// the whole new state at once, with the engine gone before it closes, so a
// status read meanwhile is never a mix of before and after.
func (r *runner) stop() {
	if r.engine == nil {
		// Down with nothing running (a start that failed, a node removed
		// before it ran): what a crashed run left goes now.
		if r.dp.RouteTable && !r.membership.KeepsHostAsFound() {
			r.dp.Device.clearNetwork(r.dp.Log)
		}
		return
	}
	engine, listeners, resolver := r.engine, r.listeners, r.resolver
	r.engine, r.listeners, r.resolver, r.routes = nil, nil, nil, nil
	r.followP2P(nil)
	r.retryAt = time.Time{}
	r.Show()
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

func (r *runner) Drop(ctx context.Context) error { return r.dp.dropKillSwitch(ctx) }

func (r *runner) Follow(ctx context.Context, due bool) error {
	if r.dp.killSwitch == nil {
		return nil
	}
	r.followLocalNetwork()
	v := killSwitchView{tun: r.tun, endpoints: dataplane.DialedEndpoints(r.membership.InUse(), r.dp.Registry, false),
		learned: r.learned, localNetwork: r.settings.Rules.LocalNetwork, due: due}
	if r.routes != nil {
		if e, ok := r.routes.exempt(); ok {
			v.connected = &e
		}
	}
	return r.dp.killSwitch(ctx, v)
}

// followLocalNetwork lays the rules out again when the local network's subnets changed: the
// toggle, or the device on another network.
func (r *runner) followLocalNetwork() {
	if r.dp.localNetwork == nil {
		return
	}
	lan := r.dp.localNetwork(r.membership.Section())
	if slices.Equal(lan, r.settings.Rules.LocalNetwork) {
		return
	}
	r.settings.Rules.LocalNetwork = lan
	if r.conn.State() == ConnectionRunning {
		_ = r.layOutRules() // logged, retried and in the status
	}
}

func (r *runner) dialed() netmap.Section { return r.settings.Transports.Dialed(r.membership.Section()) }

func (r *runner) followP2P(engine *dataplane.Engine) {
	r.dp.p2p.follow(r.membership.Map().Header().SpaceID, r.dialed(), r.dp.Registry, engine, r.dp.Blobs)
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
	_ = r.Follow(ctx, false)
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
			r.listeners.reconcile(ctx, append(r.dp.Inbound.Listeners(r.membership.Section()), r.dp.p2p.listener(r.membership.Section(), r.dp.Registry)...))
			ended = r.listeners.ended
		}
		var networkChanged <-chan struct{}
		if r.routes != nil {
			networkChanged = r.routes.rt.Changed()
		}
		_ = r.Follow(ctx, false)
		r.Show()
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
			r.commands.TakeMap(ctx, env)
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
		case t := <-r.dp.turns:
			t.done <- t.do(ctx)
			if r.conn.HasQuit() {
				return nil
			}
		case ups := <-r.dp.dnsUpstreams:
			r.setUpstreams(ups)
		}
	}
}

func (r *runner) Use(s domain.Settings) {
	s.Rules.LocalNetwork = r.settings.Rules.LocalNetwork
	r.settings = s
}

func (r *runner) mode() routetable.Mode { return routetable.Mode(r.settings.Mode) }

// linkOptions gives each transport what somebody set of its links.
func linkOptions(redial map[string]path.LossRedial, timings map[string]netmap.LinkTiming) map[string]path.LinkOptions {
	out := map[string]path.LinkOptions{}
	for name, r := range redial {
		out[name] = path.LinkOptions{LossRedial: r}
	}
	for name, t := range timings {
		o := out[name]
		o.WakeupLimit = t.WakeupLimit
		if i := t.IdleCheck; i != nil {
			o.IdleCheck = &path.Range{Min: i.Min, Max: i.Max}
		}
		out[name] = o
	}
	return out
}

func (r *runner) LayOut() error {
	if r.engine == nil {
		return nil
	}
	chosen := choiceOf(r.settings.Rules)
	r.dp.report.set(func(p *report) { p.switching = chosen })
	err := r.layOutRules()
	// layoutFailed goes with the choice: Show would leave a moment
	// showing this one with the previous one's layout failure.
	r.dp.report.set(func(p *report) { p.chosen, p.switching, p.layoutFailed = chosen, ruleChoice{}, r.rulesPending })
	return err
}

func (r *runner) Unprotected() error {
	if err := r.guard.problem(); dns.Unprotected(err) {
		return fmt.Errorf("%w: %w", ErrDNSUnprotected, err)
	}
	return nil
}

// layOutRules leaves a failure to the next Apply, which lays out the rules the
// engine kept. An unavailable split tunnel is no failure here: it is enforced failing
// closed.
func (r *runner) layOutRules() error {
	err := r.engine.SetRules(r.settings.Rules)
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
	r.dp.Log.Warn("laying out the rules failed, retrying", "split_tunnel", r.settings.Rules.SplitTunnel, "in", r.dp.tuning.retryAfter, "err", path.RedactError(err))
	if routedChoice(st.Rules) == choiceOf(r.settings.Rules) {
		return fmt.Errorf("%w: %w", ErrSplitTunnelIncomplete, err)
	}
	return fmt.Errorf("%w: %w", ErrSplitTunnelNotEnforced, err)
}

// Show updates the device's report, then tells the events that state shows:
// those recorded, then the problems the report didn't show before.
func (r *runner) Show() {
	n := 0
	if r.listeners != nil {
		n = len(r.listeners.serving)
	}
	links := r.membership.Section().Links
	noEndpoint := len(links) > 0 && !slices.ContainsFunc(links, func(l netmap.Link) bool { return len(l.Endpoints) > 0 })
	r.dp.report.set(func(p *report) {
		p.show(r.membership, r.conn)
		p.engine, p.listeners, p.dns = r.engine, n, r.guard.problem
		p.retrying = !r.retryAt.IsZero() && r.conn.State() != ConnectionStopped
		p.noEndpoint, p.layoutFailed = noEndpoint, r.rulesPending
		p.dnsNoUpstream = r.noUpstream()
		p.exitDeadline = r.dp.tuning.exitDeadline
	})
	// Read here because both change on their own: the route table recovers and
	// fails again, the OS's resolver configuration may change what it says.
	dnsUnprotected := r.engine != nil && dns.Unprotected(r.guard.problem())
	routeTableFailing := r.routes != nil && r.routes.Status().Error != ""
	version := r.membership.Map().Header().Version
	tellRecorded(r.membership, r.conn, r.dp.Log, r.dp.events)
	if dnsUnprotected && !r.shown.dnsUnprotected {
		r.dp.events.emit(EventDNSUnprotected, version)
	}
	if routeTableFailing && !r.shown.routeTableFailing {
		r.dp.events.emit(EventRouteTableNotEnforced, version)
	}
	r.shown.dnsUnprotected, r.shown.routeTableFailing = dnsUnprotected, routeTableFailing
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
	r.retryAt = time.Time{}
	r.commands.Retry(ctx)
}

// A successful Apply also lays out rules whose layout failed (rulesPending). picked
// is the entry node whose transports were just picked, if any were.
func (r *runner) Apply(ctx context.Context, picked netmap.NodeID) {
	if r.engine == nil {
		return
	}
	r.followP2P(r.engine)
	if err := r.engine.ApplyOwn(ctx, r.dialed(), dataplane.OwnSettings{Rules: r.settings.Rules,
		Links: linkOptions(r.dp.LossRedial, r.settings.Links), RedialInterval: r.settings.RedialInterval, Picked: picked}); err != nil {
		r.retryAt = time.Now().Add(r.dp.tuning.retryAfter)
		failed := failedApply{version: r.membership.Map().Header().Version, step: r.engine.Status().LastApplyError}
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
		r.dp.Log.Info("rules laid out", "split_tunnel", r.settings.Rules.SplitTunnel)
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
	if r.engine == nil && r.membership.Out() {
		r.dp.Blobs.Update(blobs.Plan{}) // the space's lists are no use now
		return
	}
	if r.engine == nil {
		// Down (disconnected, or a start to retry): the lists stay, on
		// disk too, but nothing is fetched or served.
		p := blobs.PlanFrom(r.membership.Map().Header().Blobs, r.membership.Section(), false, r.tun, r.dp.ServeBlobs)
		r.dp.Blobs.Update(blobs.Plan{Want: p.Want})
		return
	}
	r.runBlobs(r.engine)
}

func (r *runner) runBlobs(engine *dataplane.Engine) {
	if r.dp.Blobs == nil {
		return
	}
	p := blobs.PlanFrom(r.membership.Map().Header().Blobs, r.dialed(), engine.Status().IPv6, r.tun, r.dp.ServeBlobs)
	p.Map = r.membership.Map()
	if r.dp.ServeBlobs {
		p.Waiting = engine.Waiting
	} else if answersP2P(r.membership.Section()) {
		p.Listen = p.Local
	}
	r.dp.Blobs.Update(p)
}

func (r *runner) applied() {
	r.updateBlobs()
	// Told once the plan has the map: the neighbors may ask for it.
	r.engine.SetMapVersion(r.membership.Map().Header().Version)
	st := r.engine.Status()
	attrs := []any{"version", r.membership.Map().Header().Version, "node", r.dp.Keys.ID, "ipv4", r.membership.Section().Node.IPv4,
		"mtu", st.MTU, "peers", len(st.Peers), "skipped", len(st.Skipped)}
	if st.IPv6 {
		attrs = append(attrs, "ipv6", r.membership.Section().Node.IPv6)
	} else {
		attrs = append(attrs, "ipv6_off", st.IPv6Off)
	}
	if n := r.membership.Section().Node; r.membership.ClosedOff() {
		attrs = append(attrs, switchAttrs(n)...)
		attrs = append(attrs, "exit", onOff(st.Exit))
	}
	if st.RouteTable.Enforced {
		attrs = append(attrs, "route_table_routes", st.RouteTable.Routes)
	}
	r.dp.Log.Info("map applied", attrs...)
}

func switchAttrs(n netmap.NodeSettings) []any {
	return []any{"ingress", onOff(n.Ingress), "relay", onOff(n.Relay), "egress", onOff(n.Egress)}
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
	attrs := []any{"version", r.membership.Map().Header().Version, "peers", len(st.Peers), "handshaken", handshaken,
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
	log    *slog.Logger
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
			s.log.Info("listener closed")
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
		log := ls.log.With("transport", l.Transport, "address", l.Address)
		lst, err := l.Open(ctx, ls.peers(l.Transport))
		if err != nil {
			ls.retryAt[l.Key] = now.Add(ls.retryAfter)
			log.Warn("opening a listener failed, retrying", "in", ls.retryAfter, "err", err)
			continue
		}
		delete(ls.retryAt, l.Key)
		s := &served{l: lst, log: log, done: make(chan struct{})}
		ls.serving[l.Key] = s
		log.Info("listening")
		go func() {
			err := ls.serve(l.Transport, lst)
			// Decide, then mark done, then signal: reconcile sees a stopped
			// listener only once done is closed.
			s.failed = !s.closed.Load() && !isClosed(l.Done)
			if s.failed {
				log.Warn("listener stopped, reopening", "in", ls.retryAfter, "err", err)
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
