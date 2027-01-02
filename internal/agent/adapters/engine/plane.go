package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/learned"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/redact"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/tun"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// DataPlane is one space's data plane on a node: a device's, or a server's
// worker's.
type DataPlane struct {
	Keys keyfile.NodeKeys
	// Maps delivers envelopes of the same space, latest-wins.
	Maps     <-chan []byte
	Registry *transport.Registry
	Inbound  Inbound
	// Interface empty is tun.DefaultName.
	Interface  string
	LossRedial map[string]path.LossRedial
	Member     *domain.Membership
	Conn       *domain.Connection
	Network    Network
	View       View
	// Log may get quotes of the map at debug level: keep it local (stderr and
	// the in-memory ring).
	Log *slog.Logger
	// StatusAttrs, if set, adds to the periodic debug status line.
	StatusAttrs func() []any
	// Blobs, if set, holds and fetches the lists the map names.
	Blobs *blobs.Service
	// OnLinks is path.Options.OnLinks.
	OnLinks func()
	// DNS runs the node's resolver on its overlay addresses.
	DNS bool
	P2P *P2P // nil: no p2p links
	// Outlet is dataplane.EngineConfig's.
	Outlet dataplane.Outlet

	// Turns are the member's requests; nil in a worker.
	Turns <-chan func(context.Context)
	// FollowEvery is how often the loop turns without anything new, the kill switch with it
	// (0: 10 s).
	FollowEvery time.Duration

	// Worker: a server's. It also serves the lists, and holds the header's whole set to
	// pass on.
	Worker bool
	// Upstreams are a worker's resolver's, and NewUpstreams delivers a later config's
	// changed list, latest-wins: with none it never falls back to the OS's
	// (docs/design/routing.md "Upstreams").
	Upstreams    []netip.AddrPort
	NewUpstreams <-chan []netip.AddrPort
	// EgressInterface: the server has an egress interface. A worker then dials the
	// endpoints the map has go by it.
	EgressInterface bool

	Tuning Tuning
}

// Tuning is the timing that tests can't wait out. Production leaves it zero.
type Tuning struct {
	Path path.Options
	// RetryAfter is the delay before a failed start, Apply or listener is
	// retried (0: RetryAfter).
	RetryAfter time.Duration
	// TableFault makes a layout fail before the router takes the new table.
	TableFault func() error
}

// Commands are what the loop has the node do (usecases.DeviceCommands).
type Commands interface {
	Begin(ctx context.Context) error
	End(within time.Duration)
	TakeMap(ctx context.Context, envelope []byte)
	Retry(ctx context.Context)
	FollowKillSwitch(ctx context.Context)
	Settings() domain.Settings
}

// Network is what the data plane runs on: the machine's, or a worker's namespace's. A start
// calls Begin first, and what it opens then goes to the engine to close, but the resolver.
type Network interface {
	Begin(m domain.Mode)
	// OpenInterface and OpenRoutes return nil for what the data plane runs without.
	OpenInterface() (dataplane.InterfaceConfigurator, error)
	OpenTUN(name string, mtu int) (wgtun.Device, error)
	OpenRoutes() (dataplane.RouteTable, error)
	OpenRepeater() dataplane.Repeater
	// OpenResolver asks the OS's resolvers without upstreams, but in a worker.
	OpenResolver(s netmap.Section, upstreams []netip.AddrPort) dataplane.Resolver
	// KeepUpstreams and Learn have the resolver's upstreams, and the addresses of p2p
	// links, reached around the tunnel.
	KeepUpstreams(ctx context.Context)
	Learn(ctx context.Context, ways []learned.Way)
	SetUpstreams(ups []netip.AddrPort)
	CloseResolver()
	// LetIn has the machine's own firewall let the space's nodes in, until RestoreSystem. It
	// comes before any of them can ask for the space's maps.
	LetIn(s netmap.Section)
	// PointSystem has the OS resolve through the node, and LetIn follow the map, and tries
	// both again itself at RetryAt (zero: never), when RetrySystem is due.
	PointSystem(s netmap.Section, ipv6 bool)
	RetryAt() time.Time
	RetrySystem(s netmap.Section, ipv6 bool)
	RestoreSystem()
	// Routed is whether the OS sends traffic into the TUN, and Changed signals that the
	// machine's network may have changed.
	Routed() bool
	Changed() <-chan struct{}
	// Clear removes what a crashed run left.
	Clear()
	// Names is how names resolve from now on, for any goroutine.
	Names() func() ports.Names
	DNSCounters() any // nil without a resolver
}

// View is what the status takes from the data plane.
type View interface {
	Show(s Shown)
	// LayingOut comes before the engine is given a choice of rules, and LaidOut after:
	// failed is what Shown.LayoutFailed says from then on.
	LayingOut(chosen rules.Local)
	LaidOut(chosen rules.Local, failed bool)
}

type Shown struct {
	Engine    *dataplane.Engine // nil while down; it closes only after a Show without it
	Listeners int
	Names     func() ports.Names
	// Retrying: a start or an Apply is due to be tried again.
	Retrying     bool
	NoEndpoint   bool
	LayoutFailed bool
}

const (
	StepTUN    dataplane.Step = "tun" // creating the TUN or taking the overlay's network configuration
	StepEngine dataplane.Step = "engine"
)

func failedAt(step dataplane.Step, err error) error {
	return &ports.StartError{Step: string(step), Err: err}
}

// RetryAfter is the wait before a failed Apply, start or listener is retried; a
// server's apply waits a random 60% to 140% of it (servers.Spaces).
const RetryAfter = 5 * time.Second

const statusEvery = 30 * time.Second

// stopTimeout bounds the last apply of the kill switch as the node returns: a hung pfctl
// mustn't hold the stop.
const stopTimeout = 10 * time.Second

func New(dp DataPlane) *Plane {
	if dp.Interface == "" {
		dp.Interface = tun.DefaultName
	}
	if dp.Tuning.RetryAfter == 0 {
		dp.Tuning.RetryAfter = RetryAfter
	}
	if dp.FollowEvery == 0 {
		dp.FollowEvery = 10 * time.Second
	}
	r := &Plane{dp: dp, maps: dp.Maps}
	if dp.Blobs != nil {
		r.blobsChanged = dp.Blobs.Subscribe()
	}
	return r
}

// Run runs the node on c until ctx ends or the member has it end (nil), or it can't start (an
// error). On return the TUN, its addresses and routes, the listeners and the path layer are
// gone.
func (r *Plane) Run(ctx context.Context, c Commands) error {
	r.commands = c
	r.Use(c.Settings())
	if err := r.commands.Begin(ctx); err != nil {
		if ctx.Err() != nil {
			return nil // a shutdown meanwhile is no failure
		}
		return err
	}
	defer r.commands.End(stopTimeout)
	if r.dp.Blobs != nil {
		// Stopped before the data plane, whose TUN its sockets are on.
		bctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); r.dp.Blobs.Run(bctx) }()
		defer func() { cancel(); <-done }()
	}
	return r.loop(ctx)
}

// Plane is the use cases' data plane and view. Only the goroutine that runs the node uses it.
type Plane struct {
	commands Commands
	dp       DataPlane
	// settings are what Use was last given, with SendDirect's local network.
	settings domain.Settings
	maps     <-chan []byte

	// Both are nil while stopped. The connection is running while engine is set.
	engine       *dataplane.Engine
	listeners    *listenerSet
	blobsChanged <-chan struct{}
	// retryAt is when to retry a failed Apply or start; zero is never.
	retryAt time.Time
	// rulesPending: laying out the rules failed; the engine holds them, and
	// the retry's Apply lays them out.
	rulesPending bool
	resting      bool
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

// Start fails with a *ports.StartError, having undone what it set up, last first. It is retried
// after RetryAfter if the connection has it so.
func (r *Plane) Start(ctx context.Context, up func()) error {
	err := r.start(ctx, up)
	if err != nil {
		r.retryAt = time.Now().Add(r.dp.Tuning.RetryAfter)
		r.dp.Log.Warn("starting the data plane failed", "version", r.dp.Member.Map().Header().Version, "err", redact.Error(err))
	}
	return err
}

func (r *Plane) start(ctx context.Context, up func()) error {
	r.dp.Network.Begin(r.settings.Mode)
	var undo undoStack
	ports, err := r.openPorts(&undo)
	if err != nil {
		undo.run()
		// A crashed run's route table outlives its data plane, and would block
		// traffic meanwhile.
		r.dp.Network.Clear()
		return err
	}
	// The resolver is the network's: engine.Close leaves it open.
	var resolver dataplane.Resolver
	if r.dp.DNS {
		upstreams := r.settings.DNSUpstreams
		if r.dp.Worker {
			upstreams = r.dp.Upstreams
		}
		resolver = r.dp.Network.OpenResolver(r.dp.Member.Section(), upstreams)
	}
	cfg := r.engineConfig(ports, resolver)
	cfg.Space, cfg.ClosedOff = transport.SpaceID(r.dp.Member.Map().Header().SpaceID), r.dp.Member.ClosedOff()
	engine, err := dataplane.NewEngine(cfg)
	if err != nil {
		r.dp.Network.CloseResolver()
		undo.run()
		return failedAt(StepEngine, err)
	}
	// The engine owns all openPorts opened now: its Close takes them down.
	undo = undoStack{func() { _ = engine.Close() }, r.dp.Network.CloseResolver, r.dp.Network.RestoreSystem}
	r.dp.Network.LetIn(r.dp.Member.Section())
	// Before Apply brings links up: a busy one tells its far end's map version
	// once.
	r.runBlobs(engine)
	if r.dp.Blobs != nil {
		r.dp.Blobs.LoadStored()
	}
	r.followP2P(engine)
	engine.SetMapVersion(r.dp.Member.Map().Header().Order())
	engine.Rest(r.resting)
	if err := engine.Apply(ctx, r.dialed()); err != nil {
		step := engine.Status().LastApplyError
		r.followP2P(nil)
		undo.run()
		r.updateBlobs()
		return failedAt(step, fmt.Errorf("applying map version %d: %w", r.dp.Member.Map().Header().Version, err))
	}
	r.engine = engine
	r.dp.P2P.mapApplied()
	up()
	r.dp.Network.KeepUpstreams(ctx)
	r.openP2PLinks(ctx)
	r.pointSystem()
	r.listeners = newListenerSet(engine, r.dp.Log, r.dp.Tuning.RetryAfter)
	r.retryAt, r.rulesPending, r.applyFailed = time.Time{}, false, failedApply{}
	r.applied()
	return nil
}

// startPorts are what a start opens for its engine to own; a nil one is what the
// data plane runs without.
type startPorts struct {
	tun      wgtun.Device
	ifc      dataplane.InterfaceConfigurator
	routes   dataplane.RouteTable
	repeater dataplane.Repeater
}

// openPorts pushes each port's Close onto undo. It fails with a *ports.StartError,
// never once the route table is open.
func (r *Plane) openPorts(undo *undoStack) (startPorts, error) {
	var p startPorts
	var err error
	if p.ifc, err = r.dp.Network.OpenInterface(); err != nil {
		return p, failedAt(StepTUN, err)
	}
	if p.ifc != nil {
		undo.push(func() { _ = p.ifc.Close() })
	}
	if p.tun, err = r.dp.Network.OpenTUN(r.dp.Interface, tunMTU); err != nil {
		return p, failedAt(StepTUN, err)
	}
	undo.push(func() { _ = p.tun.Close() })
	if p.routes, err = r.dp.Network.OpenRoutes(); err != nil {
		return p, failedAt(dataplane.StepRouteTable, err)
	}
	if p.routes != nil {
		undo.push(func() { _ = p.routes.Close() })
	}
	if p.repeater = r.dp.Network.OpenRepeater(); p.repeater != nil {
		undo.push(func() { _ = p.repeater.Close() })
	}
	return p, nil
}

// engineConfig leaves the space, and whether the node runs closed off, to the caller.
func (r *Plane) engineConfig(p startPorts, resolver dataplane.Resolver) dataplane.EngineConfig {
	cfg := dataplane.EngineConfig{
		ID:           r.dp.Keys.ID,
		WireGuardKey: r.dp.Keys.WireGuard,
		Registry:     r.dp.Registry,
		TUN:          p.tun,
		Interface:    p.ifc,
		RouteTable:   p.routes,
		Repeater:     p.repeater,
		LAN:          r.settings.Mode == domain.ModeLAN,
		DNS:          resolver,
		Outlet:       r.dp.Outlet,
		Path:         r.dp.Tuning.Path,
		Log:          r.dp.Log,
		Rules:        r.settings.Rules,
		TableFault:   r.dp.Tuning.TableFault,

		EgressInterface:  r.dp.EgressInterface,
		SuspendIdleLinks: r.settings.SuspendIdleLinks,
	}
	cfg.Path.Links, cfg.Path.RedialInterval = linkOptions(r.dp.LossRedial, r.settings.Links), r.settings.RedialInterval
	if r.dp.OnLinks != nil {
		cfg.Path.OnLinks = r.dp.OnLinks
	}
	if b := r.dp.Blobs; b != nil {
		cfg.Path.OnUp = b.AskAgain
		cfg.Path.OnVersion = func(from path.NodeID, version uint64) { b.MapVersionHeard(netmap.NodeID(from), version) }
		// The current map's lists once held, the previous version until then.
		cfg.Blobs = func(ref netmap.BlobRef) ([]byte, bool) { return b.Get(ref.SHA256) }
		cfg.StandIn = b.Latest
		cfg.Listens = b.Listens
	}
	return cfg
}

func (r *Plane) Stop() {
	r.stop()
	r.retryAt = time.Time{}
	r.updateBlobs()
}

// stop's callers move the connection (and take the map) first: the report gets
// the whole new state at once, with the engine gone before it closes, so a
// status read meanwhile is never a mix of before and after.
func (r *Plane) stop() {
	if r.engine == nil {
		// Down with nothing running (a start that failed, a node removed
		// before it ran): what a crashed run left goes now.
		if !r.dp.Member.KeepsHostAsFound() {
			r.dp.Network.Clear()
		}
		return
	}
	engine, listeners := r.engine, r.listeners
	r.engine, r.listeners = nil, nil
	r.followP2P(nil)
	r.retryAt = time.Time{}
	r.Show()
	r.dp.Network.RestoreSystem()
	r.dp.Network.CloseResolver()
	listeners.closeAll()
	if err := engine.Close(); err != nil {
		r.dp.Log.Warn("closing the data plane", "err", err)
	}
	listeners.wait()
	r.dp.Inbound.Stop()
}

func (r *Plane) Entries() (entries []netip.AddrPort, routed bool) {
	for _, e := range dataplane.DialedEndpoints(r.dp.Member.InUse(), r.dp.Registry, false) {
		entries = append(entries, e.Address)
	}
	return entries, r.engine != nil && r.dp.Network.Routed()
}

func (r *Plane) SendDirect(localNetwork []netip.Prefix) {
	if slices.Equal(localNetwork, r.settings.Rules.LocalNetwork) {
		return
	}
	r.settings.Rules.LocalNetwork = localNetwork
	// Not with the engine that a change of mode is about to stop: the kill switch is
	// narrow, and stays so until the new one runs.
	if r.dp.Conn.State() == domain.ConnectionRunning {
		_ = r.layOutRules() // logged, retried and in the status
	}
}

func (r *Plane) pointSystem() {
	r.dp.Network.PointSystem(r.dp.Member.Section(), r.engine.Status().IPv6)
}

func (r *Plane) dialed() netmap.Section { return r.settings.Transports.Dialed(r.dp.Member.Section()) }

func (r *Plane) followP2P(engine *dataplane.Engine) {
	r.dp.P2P.follow(r.dp.Member.Map().Header().SpaceID, r.dialed(), r.dp.Registry, engine, r.dp.Blobs)
}

// openP2PLinks puts in place what a device's p2p links may send to, those outside the
// space included, where the kill switch has to know (DeviceWays.Awaited), and takes away what they gave back.
func (r *Plane) openP2PLinks(ctx context.Context) {
	if r.dp.P2P.changed() == nil {
		return
	}
	r.dp.P2P.layWays(func(ways []learned.Way) {
		r.dp.Network.Learn(ctx, ways)
		r.commands.FollowKillSwitch(ctx)
	})
}

func (r *Plane) loop(ctx context.Context) error {
	retry := time.NewTimer(time.Hour)
	retry.Stop()
	defer retry.Stop()
	status := time.NewTicker(statusEvery)
	defer status.Stop()
	reapply := time.NewTicker(r.dp.FollowEvery)
	defer reapply.Stop()
	for {
		if r.engine != nil {
			r.engine.DropExpired()
		}
		var ended <-chan struct{}
		if r.listeners != nil {
			r.listeners.reconcile(ctx, append(r.dp.Inbound.Listeners(r.dp.Member.Section()), r.dp.P2P.listener(r.dp.Member.Section(), r.dp.Registry)...))
			ended = r.listeners.ended
		}
		var networkChanged <-chan struct{}
		if r.engine != nil {
			networkChanged = r.dp.Network.Changed()
		}
		statusDue, reapplyDue := status.C, reapply.C
		if r.resting {
			statusDue, reapplyDue = nil, nil
		}
		r.commands.FollowKillSwitch(ctx)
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
		case <-r.dp.P2P.changed():
			r.openP2PLinks(ctx)
		case <-ended:
		case <-retry.C:
			r.retry(ctx)
		case <-r.blobsChanged:
			r.reloadRules()
		case <-statusDue:
			r.logStatus()
		case <-reapplyDue:
		case <-networkChanged:
		case do := <-r.dp.Turns:
			do(ctx)
			if r.dp.Conn.HasQuit() || r.dp.Conn.Restarts() {
				return nil
			}
		case r.dp.Upstreams = <-r.dp.NewUpstreams:
			r.dp.Network.SetUpstreams(r.dp.Upstreams)
		}
	}
}

func (r *Plane) Rest(resting bool) <-chan struct{} {
	r.resting = resting
	if r.engine != nil {
		return r.engine.Rest(resting)
	}
	return nothing()
}

func nothing() <-chan struct{} {
	none := make(chan struct{})
	close(none)
	return none
}

func (r *Plane) Refresh() <-chan struct{} {
	if r.engine != nil {
		return r.engine.Refresh()
	}
	return nothing()
}

// Moved while there is no engine says nothing: the next one's links are dialed anew anyway.
func (r *Plane) Moved(online bool) {
	if r.engine != nil {
		r.engine.Moved(online)
	}
}

func (r *Plane) Use(s domain.Settings) {
	s.Rules.LocalNetwork = r.settings.Rules.LocalNetwork
	r.settings = s
}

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

func (r *Plane) LayOut() error {
	if r.engine == nil {
		return nil
	}
	r.dp.View.LayingOut(r.settings.Rules)
	err := r.layOutRules()
	r.dp.View.LaidOut(r.settings.Rules, r.rulesPending)
	return err
}

func (r *Plane) Names() ports.Names { return r.dp.Network.Names()() }

// layOutRules leaves a failure to the next Apply, which lays out the rules the
// engine kept. An unavailable split tunnel is no failure here: it is enforced failing
// closed.
func (r *Plane) layOutRules() error {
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
	r.retryAt = time.Now().Add(r.dp.Tuning.RetryAfter)
	r.dp.Log.Warn("laying out the rules failed, retrying", "split_tunnel", r.settings.Rules.SplitTunnel, "in", r.dp.Tuning.RetryAfter, "err", redact.Error(err))
	if st.Rules.SplitTunnel == r.settings.Rules.SplitTunnel && st.Rules.Exit == r.settings.Rules.Exit {
		return fmt.Errorf("%w: %w", ports.ErrSplitTunnelIncomplete, err)
	}
	return err
}

func (r *Plane) Show() {
	n := 0
	if r.listeners != nil {
		n = len(r.listeners.serving)
	}
	links := r.dp.Member.Section().Links
	noEndpoint := len(links) > 0 && !slices.ContainsFunc(links, func(l netmap.Link) bool { return len(l.Endpoints) > 0 })
	r.dp.View.Show(Shown{Engine: r.engine, Listeners: n, Names: r.dp.Network.Names(), NoEndpoint: noEndpoint, LayoutFailed: r.rulesPending,
		Retrying: !r.retryAt.IsZero() && r.dp.Conn.State() != domain.ConnectionStopped})
}

func (r *Plane) nextRetry() (time.Time, bool) {
	at, ok := r.retryAt, !r.retryAt.IsZero()
	if d := r.dp.Network.RetryAt(); !d.IsZero() && (!ok || d.Before(at)) {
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
func (r *Plane) retry(ctx context.Context) {
	if d := r.dp.Network.RetryAt(); r.engine != nil && !d.IsZero() && !time.Now().Before(d) {
		r.dp.Network.RetrySystem(r.dp.Member.Section(), r.engine.Status().IPv6)
	}
	if r.retryAt.IsZero() || time.Now().Before(r.retryAt) {
		return
	}
	r.retryAt = time.Time{}
	r.commands.Retry(ctx)
}

// A successful Apply also lays out rules whose layout failed (rulesPending). picked
// is the entry node whose transports were just picked, if any were.
func (r *Plane) Apply(ctx context.Context, picked netmap.NodeID) {
	if r.engine == nil {
		return
	}
	r.handToLeftOut(ctx)
	r.followP2P(r.engine)
	if err := r.engine.ApplyOwn(ctx, r.dialed(), dataplane.OwnSettings{Rules: r.settings.Rules,
		Links: linkOptions(r.dp.LossRedial, r.settings.Links), RedialInterval: r.settings.RedialInterval,
		SuspendIdleLinks: r.settings.SuspendIdleLinks, Picked: picked}); err != nil {
		r.retryAt = time.Now().Add(r.dp.Tuning.RetryAfter)
		failed := failedApply{version: r.dp.Member.Map().Header().Version, step: r.engine.Status().LastApplyError}
		level := slog.LevelWarn
		if failed == r.applyFailed {
			level = slog.LevelDebug // the same failure, retried every RetryAfter
		}
		r.applyFailed = failed
		r.dp.Log.Log(ctx, level, "applying the map failed, retrying", "version", failed.version,
			"step", failed.step, "in", r.dp.Tuning.RetryAfter, "err", redact.Error(err))
		return
	}
	r.applyFailed = failedApply{}
	if r.rulesPending {
		r.rulesPending = false
		r.dp.Log.Info("rules laid out", "split_tunnel", r.settings.Rules.SplitTunnel)
	}
	r.retryAt = time.Time{}
	r.dp.P2P.mapApplied()
	r.openP2PLinks(ctx)
	r.pointSystem()
	r.applied()
}

// handToLeftOut gives a new map to the neighbors it leaves out, over the links that it ends.
func (r *Plane) handToLeftOut(ctx context.Context) {
	if r.dp.Blobs == nil {
		return
	}
	var leftOut []netmap.NodeID
	for _, n := range r.engine.Status().Neighbors {
		if id := netmap.NodeID(n.Node); !domain.HasNeighbor(r.dp.Member.Section(), id) && r.engine.LinkUp(id) {
			leftOut = append(leftOut, id)
		}
	}
	m := r.dp.Member.Map()
	r.dp.Blobs.HandToLeftOut(ctx, m, leftOut, func(to netmap.NodeID) {
		r.engine.SetMapVersion(m.Header().Order())
		r.engine.TellMapVersion(to)
	})
}

func (r *Plane) reloadRules() {
	if r.engine == nil {
		return
	}
	if err := r.engine.ReloadRules(); err != nil && !errors.Is(err, rules.ErrSplitTunnelUnavailable) {
		r.dp.Log.Warn("recompiling the rules with new lists", "err", err)
	}
}

func (r *Plane) updateBlobs() {
	if r.dp.Blobs == nil {
		return
	}
	if r.engine == nil && r.dp.Member.Out() {
		r.dp.Blobs.Update(blobs.Plan{}) // the space's lists are no use now
		return
	}
	if r.engine == nil {
		// Down (disconnected, or a start to retry): the lists stay, on
		// disk too, but nothing is fetched or served.
		p := blobs.PlanFrom(r.dp.Member.Map().Header().Blobs, r.dp.Member.Section(), false, r.dp.Interface, r.dp.Worker)
		r.dp.Blobs.Update(blobs.Plan{Want: p.Want})
		return
	}
	r.runBlobs(r.engine)
}

func (r *Plane) runBlobs(engine *dataplane.Engine) {
	if r.dp.Blobs == nil {
		return
	}
	p := blobs.PlanFrom(r.dp.Member.Map().Header().Blobs, r.dialed(), engine.Status().IPv6, engine.TUNName(), r.dp.Worker)
	p.Map, p.Linked, p.Waiting = r.dp.Member.Map(), engine.Linked, engine.Waiting
	if s := r.dp.Member.Section(); !r.dp.Worker && (domain.AnswersNeighbors(s) || !s.TelemetryKey.IsZero()) {
		p.KeepsNews = !s.Node.Ingress && s.TelemetryKey.IsZero()
		p.Listen, p.KeepsMap = p.Local, !s.Node.Ingress
	}
	r.dp.Blobs.Update(p)
}

func (r *Plane) applied() {
	r.updateBlobs()
	// Told once the plan has the map: the neighbors may ask for it.
	r.engine.SetMapVersion(r.dp.Member.Map().Header().Order())
	st := r.engine.Status()
	attrs := []any{"version", r.dp.Member.Map().Header().Version, "node", r.dp.Keys.ID, "ipv4", r.dp.Member.Section().Node.IPv4,
		"mtu", st.MTU, "peers", len(st.Peers), "skipped", len(st.Skipped)}
	if st.IPv6 {
		attrs = append(attrs, "ipv6", r.dp.Member.Section().Node.IPv6)
	} else {
		attrs = append(attrs, "ipv6_off", st.IPv6Off)
	}
	if n := r.dp.Member.Section().Node; r.dp.Member.ClosedOff() {
		attrs = append(attrs, "ingress", onOff(n.Ingress), "relay", onOff(n.Relay), "egress", onOff(n.Egress))
		attrs = append(attrs, "exit", onOff(st.Exit))
	}
	if st.RouteTable.Enforced {
		attrs = append(attrs, "route_table_routes", st.RouteTable.Routes)
	}
	r.dp.Log.Info("map applied", attrs...)
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func (r *Plane) logStatus() {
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
	attrs := []any{"version", r.dp.Member.Map().Header().Version, "peers", len(st.Peers), "handshaken", handshaken,
		"neighbors", len(st.Neighbors), "links_up", up, "listeners", len(r.listeners.serving),
		"no_path", st.Path.NoPath, "no_route", st.Router.NoRoute}
	if c := r.dp.Network.DNSCounters(); c != nil {
		attrs = append(attrs, "dns", c)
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
