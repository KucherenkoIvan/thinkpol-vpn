package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/KucherenkoIvan/go-kernel/app"
	"github.com/KucherenkoIvan/go-kernel/observability"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
)

// Node is a node ready to run: its configuration and state are read and checked,
// nothing on the host is touched yet.
type Node struct {
	cfg   Config
	state State
	// watcher and a device's blobs and p2p are set by Adapters (openMaps).
	watcher *mapWatcher
	blobs   *blobs.Service
	p2p     *p2pLinks
	logs    Logs
	plat    Platform
	// conn is set as the node starts, under the host lock
	// (takeConnectChoice), then moved only by the goroutine that runs the
	// node. bootChoice: this boot has no record yet, so the start records its
	// choice, and a restart in this boot follows it whatever the
	// configuration says by then.
	conn       connection
	bootChoice bool

	report      report
	requests    chan connectRequest
	subscribers []func(Event)
	// stopped is closed once the node's adapter returned.
	stopped    chan struct{}
	tuning     tuning
	crashTrace *CrashTrace

	// settingsMu guards preferences, PreferencesFile as it was decoded; reads
	// take it too.
	settingsMu  sync.Mutex
	preferences *preferencesv1.Preferences
	// choiceTurn (one slot) has one rulesRequest at a time, waited for under the
	// caller's ctx, so a stopped node's store and its report keep one order.
	// Never wait for it holding settingsMu: the request's take, on the node's
	// goroutine, takes settingsMu.
	choiceTurn    chan struct{}
	rulesRequests chan rulesRequest
	// killSwitchRequests tells the node's goroutine a toggle was stored; it
	// closes the channel sent once it acted.
	killSwitchRequests chan chan struct{}
	// rememberMu serializes the record's writes; choice is the connect
	// choice the node last took, which a Disconnect that never reached it
	// writes back.
	rememberMu sync.Mutex
	choice     bool
	// ks and quit (a Quit was taken) are used only on the node's goroutine.
	ks   killSwitchKeeper
	quit bool
}

// Prepare reads and checks what a node runs from: a node whose map is invalid
// never starts.
func Prepare(cfg Config, logs Logs, plat Platform) (*Node, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	cfg.DataDir = filepath.Clean(cfg.DataDir)
	if cfg.MapFile != "" {
		cfg.MapFile = filepath.Clean(cfg.MapFile)
	}
	if logs.Logger == nil {
		logs.Logger = slog.New(slog.DiscardHandler)
	}
	st, err := LoadState(cfg)
	if err != nil {
		return nil, err
	}
	st.Section, st.leftOut = cfg.Allowed.narrow(st.Section)
	for _, name := range st.Unexpected {
		logs.Warn("something that isn't the node's is in its directories; it is not used", "entry", name)
	}
	if st.OwnMapUnused {
		logs.Warn("space/map.bin is not used: the map comes from elsewhere", "map", st.MapPath)
	}
	if plat.ConnectRecord == nil {
		return nil, errors.New("agent: the platform keeps no connect record")
	}
	n := &Node{
		cfg: cfg, state: st, logs: logs, plat: plat,
		requests: make(chan connectRequest), stopped: make(chan struct{}), rulesRequests: make(chan rulesRequest), choiceTurn: make(chan struct{}, 1),
		killSwitchRequests: make(chan chan struct{}),
		ks:                 killSwitchKeeper{newKS: plat.NewKillSwitch, every: plat.reapplyEvery(), log: logs.Logger},
	}
	n.preferences = st.Preferences
	chosen := n.settings()
	n.report = report{mode: cfg.Mode, space: st.Trust.SpaceID, version: st.Map.Header().Version, removed: st.Removed,
		section: st.Section, mismatch: modeMismatch(cfg.Mode, st.Section.Node.Kind), connectOnBoot: chosen.ConnectOnBoot}
	n.report.take(chosen)
	if cfg.Mode != ModeServer {
		n.report.killSwitch = n.killSwitchSettings().notApplied()
		n.report.routeScope, n.report.addressRules = chosen.RouteScope, addressRules(st.Preferences)
	}
	return n, nil
}

// takeConnectChoice must run under the host lock, which `thinkpol rollback`
// records the boot's choice under: a start reads the record after a rollback's,
// or runs before the rollback can take the lock.
func (n *Node) takeConnectChoice() {
	connect, recorded := startConnected(n.cfg, n.settings().ConnectOnBoot, n.plat.ConnectRecord, n.logs)
	n.conn = newConnection(connect, n.state.Removed || modeMismatch(n.cfg.Mode, n.state.Section.Node.Kind))
	n.bootChoice = !recorded && keepsConnect(n.cfg)
	n.choice = !n.conn.stopped()
	n.report.set(func(p *report) { p.conn = n.conn.state })
}

func keepsConnect(cfg Config) bool { return cfg.Service }

// startConnected: under the service, this boot's record decides (recorded true),
// else the device's connect-on-boot (onBoot); run by hand, Config.Connect does.
func startConnected(cfg Config, onBoot bool, rec ConnectRecord, logs Logs) (connect, recorded bool) {
	if !keepsConnect(cfg) {
		return cfg.Connect, false
	}
	connect, ok, err := rec.Load()
	switch {
	case err != nil:
		logs.Warn("the connect choice of this boot can't be read: starting as connect-on-boot says", "connect_on_boot", onOff(onBoot), "err", err)
		return onBoot, false
	case !ok:
		return onBoot, false
	}
	logs.Info("starting as recorded in this boot", "connect", connect)
	return connect, true
}

// remember records a connect choice before it is acted on; a failure is only
// logged.
func (n *Node) remember(connect bool) {
	n.record(func() bool { n.choice = connect; return connect })
}

// record holds rememberMu over the write (the record is replaced through one
// temporary file name) and over pick, so the node's choice is read and written
// in the same order as the record.
func (n *Node) record(pick func() bool) {
	if !keepsConnect(n.cfg) {
		return
	}
	n.rememberMu.Lock()
	defer n.rememberMu.Unlock()
	connect := pick()
	if err := n.plat.ConnectRecord.Save(connect); err != nil {
		n.logs.Error("recording the connect request failed: a restart in this boot starts as configured", "connect", connect, "err", err)
	}
}

// PrepareService writes config.json where there is none and init's flags were
// given, and returns the mode the service is installed for. A server in
// container isolation is an error: the host's service manager never runs it in
// that container, so every start would be refused. The file is written last,
// once everything about it was checked; note says what became of the flags.
func PrepareService(at Config, init *ConfigInit) (mode Mode, note string, err error) {
	path := at.ConfigPath
	cfg, err := readOperatorSettings(at)
	var file []byte
	switch {
	case init.given() && (cfg.builtin || errors.As(err, new(noConfigError))):
		var written Config
		file, written, err = init.file()
		cfg.Mode, cfg.Isolation = written.Mode, written.Isolation
		note = "wrote " + path
	case init.given():
		note = "warning: " + path + " is there already: -mode, -roles, -transports and -isolation are for a new one, and weren't used"
	}
	if err != nil {
		return "", "", err
	}
	if cfg.Mode == ModeServer && cfg.Isolation == supervisor.IsolationContainer {
		return "", "", &ConfigError{fmt.Errorf("%s: key %q: container, the default, is a server run in a container, not by the host's service manager: "+
			`set "server": {"isolation": "supervisor"} (for a new file, -isolation supervisor)`, path, "server.isolation")}
	}
	if OutsideSpace(cfg) {
		note = strings.TrimPrefix(note+"\nin no space yet: thinkpol join <link> joins one", "\n")
	} else if _, err := LoadState(cfg); err != nil {
		return "", "", err
	}
	if file != nil {
		if err := createConfigFile(path, file); err != nil {
			return "", "", err
		}
	}
	return cfg.Mode, note, nil
}

func knownDevice(cfg Config) bool {
	cfg, err := readOperatorSettings(cfg)
	return err == nil && cfg.Mode == ModeDevice
}

func (n *Node) Status() Status { return n.report.status() }

// Connect returns once the data plane is up and its kill switch follows, or why
// it failed to start (a *StartError). A device removed from its space comes up
// once a map includes it again.
func (n *Node) Connect(ctx context.Context) error { return n.request(ctx, true) }

// Disconnect returns once the data plane is down and its kill switch follows. The
// choice is recorded for the boot before the node hears of it, so a node that
// can't act on it (busy with a first start that fails: ErrNotRunning) starts
// disconnected next time. A caller whose ctx ends first while the node still runs
// puts the node's own choice back in the record.
func (n *Node) Disconnect(ctx context.Context) error {
	if n.Mode() == ModeServer {
		return ErrServerMode
	}
	n.record(func() bool { return false })
	taken, err := n.ask(ctx, connectRequest{})
	if !taken {
		select {
		case <-n.stopped:
		default:
			n.record(func() bool { return n.choice })
		}
	}
	return err
}

// SetSplitTunnel's error is ErrSplitTunnelUnavailable or one of changeRules'.
func (n *Node) SetSplitTunnel(ctx context.Context, splitTunnel string) error {
	if n.Mode() == ModeServer {
		return ErrServerMode
	}
	v, err := rules.ParseSplitTunnel(splitTunnel)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnknownSplitTunnel, err)
	}
	return n.choose(ctx, netmap.NodeID{}, func(p *preferencesv1.Preferences) { p.SplitTunnel = splitTunnels[v].Enum() }, "split_tunnel", v)
}

// SetRouteScope sets what the device takes into the tunnel. One that is connected
// has a new data plane when it returns, or a *StartError: the choice is kept, and
// the start retried.
func (n *Node) SetRouteScope(ctx context.Context, scope routetable.RouteScope) error {
	if n.Mode() == ModeServer {
		return ErrServerMode
	}
	stored := preferencesv1.RouteScope_ROUTE_SCOPE_OVERLAY
	if scope == routetable.RouteScopeAll {
		stored = preferencesv1.RouteScope_ROUTE_SCOPE_ALL
		if !n.report.hasExit() {
			return ErrNoExit
		}
	}
	return ignoreUnavailable(n.choose(ctx, netmap.NodeID{}, func(p *preferencesv1.Preferences) { p.RouteScope = &stored }, "route_scope", scope))
}

// SetAddressRules replaces the member's own rules: cidr ones, to Direct, Block or
// rules.ToExit. Its error is one of choose's.
func (n *Node) SetAddressRules(ctx context.Context, own []netmap.Rule) error {
	if n.Mode() == ModeServer {
		return ErrServerMode
	}
	stored := &preferencesv1.AddressRules{}
	for _, r := range own {
		stored.Rules = append(stored.Rules, &preferencesv1.AddressRule{Prefix: r.Match.Prefix.String(), Action: addressActions[r.Action]})
	}
	return ignoreUnavailable(n.choose(ctx, netmap.NodeID{}, func(p *preferencesv1.Preferences) { p.AddressRules = stored }, "rules", len(own)))
}

// SetExit picks one of Status.Exits, or the space's choice (empty). Its errors are
// SetSplitTunnel's, and ErrUnknownExit.
func (n *Node) SetExit(ctx context.Context, exit string) error {
	if n.Mode() == ModeServer {
		return ErrServerMode
	}
	if exit != "" && !slices.Contains(n.Status().Exits, exit) {
		return ErrUnknownExit
	}
	return n.choose(ctx, netmap.NodeID{}, func(p *preferencesv1.Preferences) {
		p.Exit = &exit
		if exit == "" {
			p.Exit = nil
		}
	}, "exit", exit)
}

// SetTransports sets how relay is dialed. Turning off the only one that is on is a
// Disconnect, and stores nothing. A choice the data plane fails to follow is stored,
// and retried as a map is.
func (n *Node) SetTransports(ctx context.Context, relay netmap.NodeID, choice TransportChoice) error {
	if n.Mode() == ModeServer {
		return ErrServerMode
	}
	relays := n.Status().Relays
	i := slices.IndexFunc(relays, func(r RelayStatus) bool { return r.ID == relay })
	if i < 0 {
		return ErrUnknownNode
	}
	if choice.Off {
		choice.Order = nil
	}
	stored := &preferencesv1.TransportChoice{Off: choice.Off}
	for _, name := range choice.Order {
		t := slices.IndexFunc(relays[i].Transports, func(t RelayTransport) bool { return t.Name == name })
		switch {
		case t < 0:
			return ErrUnknownTransport
		case relays[i].Transports[t].FallbackOnly:
			return ErrFallbackOnly
		case !slices.Contains(stored.Order, name):
			stored.Order = append(stored.Order, name)
		}
	}
	otherOn := func(r RelayStatus) bool { return r.ID != relay && !r.Choice.Off && len(r.Transports) > 0 }
	if choice.Off && !slices.ContainsFunc(relays, otherOn) {
		return n.Disconnect(ctx)
	}
	return n.choose(ctx, relay, func(p *preferencesv1.Preferences) {
		// An Off that isn't in force would be again with this choice.
		maps.DeleteFunc(p.TransportChoices, func(id string, c *preferencesv1.TransportChoice) bool {
			return c.GetOff() && slices.ContainsFunc(relays, func(r RelayStatus) bool { return r.ID.String() == id && !r.Choice.Off })
		})
		if !choice.Off && len(stored.Order) == 0 {
			delete(p.TransportChoices, relay.String())
			return
		}
		if p.TransportChoices == nil {
			p.TransportChoices = map[string]*preferencesv1.TransportChoice{}
		}
		p.TransportChoices[relay.String()] = stored
	}, "relay", relay, "off", choice.Off, "transports", stored.Order)
}

// ignoreUnavailable: a split tunnel the space can't build is news only to who picks it.
func ignoreUnavailable(err error) error {
	if errors.Is(err, ErrSplitTunnelUnavailable) {
		return nil
	}
	return err
}

// choose stores a choice and has the data plane follow it, one at a time; said is
// what the log says of it. relay is the one whose transports were picked, else zero. A
// caller whose ctx ends before the node took the request changed nothing; once taken, it gets the outcome.
//
// ErrSplitTunnelNotEnforced and ErrSplitTunnelIncomplete mean the choice is stored;
// so does ErrNotRunning from a stopped node, whose next start uses it.
func (n *Node) choose(ctx context.Context, relay netmap.NodeID, set func(*preferencesv1.Preferences), said ...any) error {
	select {
	case n.choiceTurn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-n.choiceTurn }()
	take := func() (DeviceSettings, error) { return n.storeChoice(set, said...) }
	done := make(chan error, 1)
	select {
	case n.rulesRequests <- rulesRequest{take: take, relay: relay, done: done}:
	case <-n.stopped:
		if err := n.takeIdle(rulesRequest{take: take}); err != nil {
			return err
		}
		return fmt.Errorf("%w: the choice is stored for its next start", ErrNotRunning)
	case <-ctx.Done():
		return ctx.Err()
	}
	// Taken: every goroutine that receives rulesRequests replies in the same
	// step. The wait ignores ctx, so the caller hears what happened. It is
	// bounded by a file write, one Engine.SetRules or Apply (its OS routing table
	// change has no deadline of its own; only the engine's Close ends it) or a
	// Disconnect and a Connect, and the kill switch's Apply or Close (on macOS
	// several pfctl runs of up to the firewall's pfctlTimeout each).
	return <-done
}

// takeIdle takes the choice while no data plane runs. Run reads the stored one
// before its data plane starts, so that start follows it.
func (n *Node) takeIdle(req rulesRequest) error {
	s, err := req.take()
	if err != nil {
		return err
	}
	n.report.set(func(p *report) { p.take(s) })
	return nil
}

func (n *Node) storeChoice(set func(*preferencesv1.Preferences), said ...any) (DeviceSettings, error) {
	n.settingsMu.Lock()
	err := n.setPreference(set)
	own := addressRules(n.preferences)
	n.settingsMu.Unlock()
	if err != nil {
		return DeviceSettings{}, err
	}
	n.logs.Info("the device's choice set", said...)
	s := n.settings()
	n.report.set(func(p *report) { p.routeScope, p.addressRules = s.RouteScope, own })
	return s, nil
}

// SetConnectOnBoot takes effect at the next boot: a start later in the same boot,
// and the running node, are left as they are.
func (n *Node) SetConnectOnBoot(on bool) error {
	if n.Mode() == ModeServer {
		return ErrServerMode
	}
	n.settingsMu.Lock()
	defer n.settingsMu.Unlock()
	if err := n.setPreference(func(p *preferencesv1.Preferences) { p.ConnectOnBoot = &on }); err != nil {
		return err
	}
	n.report.set(func(r *report) { r.connectOnBoot = on })
	n.logs.Info("connect-on-boot set: from the next boot", "connect_on_boot", onOff(on))
	return nil
}

func (n *Node) request(ctx context.Context, connect bool) error {
	_, err := n.ask(ctx, connectRequest{connect: connect})
	return err
}

func (n *Node) ask(ctx context.Context, req connectRequest) (taken bool, err error) {
	if n.Mode() == ModeServer {
		return false, ErrServerMode
	}
	done := make(chan error, 1)
	req.done = done
	select {
	case n.requests <- req:
	case <-n.stopped:
		return false, ErrNotRunning
	case <-ctx.Done():
		return false, ctx.Err()
	}
	select {
	case err := <-done:
		return true, err
	case <-ctx.Done():
		return true, ctx.Err()
	}
}

func (n *Node) Mode() Mode { return n.cfg.Mode }

// KeepLastRun keeps and logs what TakeCrashTrace found. Call it before the node
// runs; a file it can't empty fails the start, stderr detached.
func (n *Node) KeepLastRun(ct *CrashTrace) error {
	if ct.Fixed != "" {
		n.logs.Warn("the crash trace file was wider than root's 0600; fixed", "file", CrashTraceFile, "fixed", ct.Fixed)
	}
	switch {
	case ct.LastRun.Crashed():
		n.logs.Warn("the previous run crashed or exited with an error; thinkpol diag shows its trace (root only)")
	case ct.LastRun.Unreadable != "":
		n.logs.Warn("the previous run's crash trace wasn't read", "why", ct.LastRun.Unreadable)
	}
	n.report.set(func(p *report) { p.lastRun = ct.LastRun })
	n.crashTrace = ct
	if n.Mode() == ModeServer {
		n.keepNoTrace()
		return nil
	}
	return ct.Release()
}

// keepNoTrace stops a server's stderr going to a crash trace (PRD S2: a server
// keeps no logs on disk). It happens under a device's service definition, when
// config.json said device as the service was installed.
func (n *Node) keepNoTrace() {
	if ct := n.crashTrace; ct != nil && ct.Tracing {
		if err := ct.detach(false); err != nil {
			n.logs.Error("a server's stderr still goes to the crash trace file", "err", err)
		}
		n.logs.Warn("a server under a device's service definition: run thinkpol service install; its stderr goes nowhere and the crash trace file is removed")
	}
	if _, err := os.Lstat(filepath.Join(n.cfg.DataDir, CrashTraceFile)); err == nil {
		n.logs.Warn("the data directory holds a crash trace, which a server keeps none of; it is not used (thinkpol service install removes it)", "entry", CrashTraceFile)
	}
}

// Subscribe has f hear the node's events, each once Status shows what it says, on
// the goroutine that runs the node: f must return quickly, and may read Status
// but not call Connect, Disconnect or what changes the rules, which wait for that
// goroutine. Call it before the node runs.
func (n *Node) Subscribe(f func(Event)) { n.subscribers = append(n.subscribers, f) }

func (n *Node) emit(ev Event) {
	for _, f := range n.subscribers {
		n.tell(f, ev)
	}
}

func (n *Node) tell(f func(Event), ev Event) {
	defer func() {
		if p := recover(); p != nil {
			n.logs.Error("an event subscriber panicked", "event", ev.Kind, "panic", p)
		}
	}()
	f(ev)
}

// routesAll is whether the TUN takes everything, and not the other nodes' addresses alone.
func (n *Node) routesAll() bool {
	return n.Mode() == ModeServer || n.settings().RouteScope != routetable.RouteScopeOverlay
}

func (n *Node) State() State { return n.state }

// Adapters are the map watcher and the node, for the caller to run with
// go-kernel's app.Run next to its own. A clean stop leaves no interface, route,
// namespace or nftables table behind. reload (SIGHUP) makes the watcher read the
// map file at once. Adapters takes the host's agent lock, held until the node
// adapter returns, or the process ends. Call it once.
func (n *Node) Adapters(reload <-chan os.Signal) ([]app.Adapter, error) {
	if err := Supported(n.Mode()); err != nil {
		return nil, err
	}
	// One node agent per host, taken before anything of this node (or the
	// caller's adapters) touches the host: a second agent would undo the
	// first's routes and resolver configuration with run's cleanups.
	unlock, err := n.plat.LockHost()
	if err != nil {
		return nil, err
	}
	if err := removeJoinFile(n.cfg.DataDir); err != nil {
		n.logs.Warn("the link this machine joined by is still on disk", "err", err)
	}
	n.takeConnectChoice()
	n.openMaps(reload)
	var ways *p2p.Transport
	if n.p2p != nil {
		ways = n.p2p.transport
	}
	reg, err := n.plat.Transports(TransportOptions{
		RoutesAll: n.routesAll, Options: n.cfg.TransportOptions, P2P: ways, Log: n.logs.Logger,
	})
	if err != nil {
		unlock()
		return nil, err
	}
	maps := make(chan []byte, 1)
	return []app.Adapter{
		{Name: "map watcher", Run: func(ctx context.Context) error { return n.watcher.run(ctx, maps) }},
		{Name: "node", Run: func(ctx context.Context) error {
			defer unlock()
			return n.run(ctx, reg, maps)
		}},
	}, nil
}

// asksRouter is whether a p2p link may have the router open a port: not where the
// kill switch keeps the LAN shut.
func (n *Node) asksRouter() bool {
	s := n.killSwitchSettings()
	return s.allowLAN || !s.active(true)
}

// openMaps sets the watcher and a device's blobs and p2p links: a server's are its
// workers'.
func (n *Node) openMaps(reload <-chan os.Signal) {
	poll := n.plat.MapPoll
	if poll == 0 {
		poll = mapPoll
	}
	n.watcher = &mapWatcher{path: n.state.MapPath, interval: poll, reload: reload, log: n.logs.Logger, last: n.state.mapFile,
		keys: n.state.Keys, newest: n.state.Map}
	if n.Mode() != ModeServer {
		log := n.spaceLog()
		n.p2p = deviceP2PLinks(n.state.Keys.WireGuard, log, n.asksRouter, n.p2pMemory())
		n.blobs = blobs.NewOnNet(blobs.Options{Store: diskBlobs{dir: n.cfg.blobDir(), log: log}, Log: log, TakeMap: n.watcher.save,
			Answers: []blobs.Answer{blobs.AnswerP2P(n.p2p.answerAsked)}}, n.plat.BlobNet)
	}
}

func (n *Node) spaceLog() *slog.Logger { return n.logs.With("space", n.state.Trust.SpaceID.String()) }

func (n *Node) run(ctx context.Context, reg *transport.Registry, maps chan []byte) error {
	defer close(n.stopped)
	defer n.ks.warnLeftInPlace()
	h := n.state.Map.Header()
	n.logs.Info("starting", "mode", n.Mode(), "space", h.SpaceID, "node", n.state.Keys.ID, "version", h.Version, "map", n.state.MapPath)
	if n.bootChoice && n.Mode() != ModeServer {
		n.remember(!n.conn.stopped())
	}
	if !n.routesAll() {
		n.logs.Info("routes: overlay only: the route table takes the other nodes' overlay addresses alone, and everything else but the links follows the system's routing (another VPN's too); the space's rules, chains and the split tunnel don't apply, names outside the space resolve direct, the kill switch isn't applied, and there is no IPv6 leak guard",
			"kill_switch", onOff(n.killSwitchSettings().on))
	}
	if !n.takeHost(ctx, reg, maps) {
		return n.ended(nil)
	}
	if n.Mode() == ModeServer {
		return n.runServer(ctx, reg, maps)
	}
	log := n.spaceLog()
	users := newProgramUsers(n.cfg, n.plat.DeviceHost, n.routesAll)
	defer runPrograms(ctx, n.cfg.Programs, n.logs.Logger, &n.report, users, attachedPrograms{reg})()
	dp := DataPlane{
		Keys:           n.state.Keys,
		Map:            n.state.Map,
		Maps:           maps,
		Allowed:        n.cfg.Allowed,
		Registry:       reg,
		Inbound:        DirectInbound(reg),
		Interface:      n.cfg.Interface,
		LinkOptions:    n.cfg.LinkOptions,
		RedialInterval: n.cfg.RedialInterval,
		Log:            log,
		Blobs:          n.blobs,
		DNS:            n.cfg.DNS,
		DNSUpstreams:   n.cfg.DNSUpstreams,
		RouteTable:     true,
		Namespace:      n.plat.WorkerHost,
		Device:         &n.plat.DeviceHost,

		report:        &n.report,
		conn:          &n.conn,
		requests:      n.requests,
		remember:      n.remember,
		events:        n.emit,
		rulesRequests: n.rulesRequests,

		killSwitch:         n.enforceKillSwitch,
		lan:                n.lan,
		killSwitchRequests: n.killSwitchRequests,
		dropKillSwitch:     n.dropKillSwitch,
		leaveHost:          n.leaveHost,
		programUsers:       users,
		p2p:                n.p2p,
	}
	chosen := n.settings()
	dp.Rules, dp.Transports, dp.RouteScope = chosen.Rules, chosen.Transports, chosen.RouteScope
	dp.tuning = n.tuning
	return n.ended(RunDataPlane(ctx, dp))
}

func (n *Node) ended(err error) error {
	if n.quit {
		return ErrQuit
	}
	return err
}

// takeHost puts back what an earlier run left on the host and waits for a map
// with a section the node runs; false once ctx ends or the member quit.
func (n *Node) takeHost(ctx context.Context, reg *transport.Registry, maps <-chan []byte) bool {
	mismatch := modeMismatch(n.Mode(), n.state.Section.Node.Kind)
	// The map says the box is a server's, so a device leaves it alone until a
	// map makes it a device. A server's own box is cleaned at once: a device
	// run's kill switch would refuse its traffic.
	leave := mismatch && n.Mode() == ModeDevice
	// The kill switch is narrowed first: until then a crashed run's lets
	// out what it let out connected (on macOS DNS to the direct upstreams
	// from any socket), and restoring the host points the OS at them.
	clean := func() {
		n.startKillSwitch(ctx, reg)
		n.restoreHost()
	}
	if !leave {
		clean()
	}
	if (n.state.Removed || mismatch) && !n.awaitSection(ctx, maps) {
		return false
	}
	if leave {
		clean()
	}
	return true
}

// startKillSwitch narrows a crashed or stopped run's kill switch to the down
// shape (or removes it, if not meant) before anything connects. A server removes
// what a device run on the host left: it would refuse the server's traffic but
// to the entries.
func (n *Node) startKillSwitch(ctx context.Context, reg *transport.Registry) {
	if n.Mode() == ModeServer {
		n.removeDeviceKillSwitch()
		return
	}
	v := killSwitchView{meantUp: !n.conn.stopped()}
	if !n.state.Removed {
		v.entries = entries(n.state.Section, reg)
	}
	v.lan = n.lan(n.state.Section)
	n.enforceKillSwitch(ctx, v)
}

func (n *Node) removeDeviceKillSwitch() {
	if n.plat.NewKillSwitch == nil {
		return
	}
	ks := n.plat.NewKillSwitch()
	if ks == nil {
		return
	}
	if err := ks.Close(); err != nil {
		n.logs.Error("a device run's kill switch is still in place and refuses the server's traffic; thinkpol service uninstall removes it", "err", err)
	}
}

func (n *Node) restoreHost() {
	if n.Mode() != ModeServer && n.conn.state != TunnelStarting {
		// A device that starts without connecting has nothing holding what a
		// crash left in the host's routing; connecting takes it over anyway.
		n.plat.clearNetwork(n.logs.Logger)
	}
	if err := n.plat.PassUsers(nil); err != nil {
		n.logs.Warn("removing the way around the kill switch of a previous run's programs failed", "err", err)
	}
	if err := n.plat.RestoreDNS(); err != nil {
		n.logs.Warn("DNS: restoring the system's resolver configuration left behind", "err", err)
	}
}

// awaitSection follows the space's maps until one gives the node a section it
// runs (true), or ctx ends or the member quits (false). A node removed while it
// was down waits here instead of failing, which under a service manager would only
// restart it over and over.
func (n *Node) awaitSection(ctx context.Context, maps <-chan []byte) bool {
	f := mapFollower{log: n.logs.Logger, keys: n.state.Keys, report: &n.report,
		removedMsg: "waiting for a map that includes it", mode: n.Mode(), allowed: n.cfg.Allowed}
	if n.state.Removed {
		f.markRemoved(n.state.Map)
	} else {
		f.cur, f.section, f.leftOut = n.state.Map, n.state.Section, n.state.leftOut
		f.check()
	}
	publish := func() {
		n.report.set(func(p *report) {
			p.version, p.removed, p.mismatch, p.conn, p.section = f.cur.Header().Version, f.removed, f.mismatch, n.conn.state, f.section
			p.serverRunning = ctx.Err() == nil
		})
	}
	keepKillSwitch := func(ctx context.Context, meantUp, due bool) { n.keepRemovedKillSwitch(ctx, f.mismatch, meantUp, due) }
	reapply := time.NewTicker(n.plat.reapplyEvery())
	defer reapply.Stop()
	publish()
	if f.removed {
		emitter(n.emit).emit(EventRemovedFromSpace, f.cur.Header().Version)
	}
	sayBack := func() {
		f.sayBack("mode", n.Mode())
		emitter(n.emit).emit(EventBackInSpace, f.cur.Header().Version)
	}
	for {
		select {
		case <-ctx.Done():
			// The kill switch stays as a crash would leave it
			// (runner.shutdown).
			stopCtx, cancel := context.WithTimeout(context.Background(), killSwitchStopTimeout)
			keepKillSwitch(stopCtx, n.dropConnection(), true)
			cancel()
			publish()
			return false
		case <-reapply.C:
			keepKillSwitch(ctx, !n.conn.stopped(), false)
		case done := <-n.killSwitchRequests:
			keepKillSwitch(ctx, !n.conn.stopped(), true)
			publish()
			close(done)
		case req := <-n.rulesRequests:
			n.takeWaitingRules(ctx, req, f.mismatch)
		case req := <-n.requests:
			err := n.takeWaitingRequest(ctx, req)
			keepKillSwitch(ctx, !n.conn.stopped(), false)
			publish()
			if req.quit && err == nil {
				err = n.leaveHost()
			}
			req.done <- err
			if n.quit {
				return false
			}
		case env, ok := <-maps:
			if !ok {
				maps = nil
				continue
			}
			taken, back := n.takeWaitingMap(ctx, &f, env)
			if !taken {
				continue
			}
			if f.out() {
				publish() // still out, on a newer map
				if back {
					sayBack()
				}
				continue
			}
			n.state.Map, n.state.Section, n.state.leftOut, n.state.Removed = f.cur, f.section, f.leftOut, false
			if n.Mode() != ModeServer && n.conn.state == TunnelRemoved {
				logRefused(n.logs.Logger, n.conn.resume())
			}
			publish()
			if back {
				sayBack()
			}
			return true
		}
	}
}

func (n *Node) takeWaitingRequest(ctx context.Context, req connectRequest) (err error) {
	if req.quit {
		if err := n.dropKillSwitch(ctx); err != nil {
			return err
		}
	}
	n.remember(req.connect)
	switch {
	case req.connect && n.conn.stopped():
		err = n.conn.connect(false)
	case !req.connect && !n.conn.stopped():
		err = n.conn.disconnect()
	}
	logRefused(n.logs.Logger, err)
	return err
}

// takeWaitingMap keeps the kill switch at once when a map moves the node into or
// out of mismatch, so the next publish doesn't show a kill switch status from
// the other role.
func (n *Node) takeWaitingMap(ctx context.Context, f *mapFollower, env []byte) (taken, back bool) {
	wasMismatch := f.mismatch
	taken, _, back = f.take(env)
	if taken && f.out() && f.mismatch != wasMismatch {
		n.keepRemovedKillSwitch(ctx, f.mismatch, !n.conn.stopped(), false)
	}
	return taken, back
}

// takeWaitingRules has the kill switch follow the split tunnel before the reply, as
// takeRules does.
func (n *Node) takeWaitingRules(ctx context.Context, req rulesRequest, mismatch bool) {
	err := n.takeIdle(req)
	n.keepRemovedKillSwitch(ctx, mismatch, !n.conn.stopped(), false)
	req.done <- err
}

// keepRemovedKillSwitch keeps a waiting device's kill switch: removed, it lets out
// no entry, as the device has none; with mismatch the host is left alone, and
// the status says not_applied whatever an earlier enforce left in it.
func (n *Node) keepRemovedKillSwitch(ctx context.Context, mismatch, meantUp, due bool) {
	switch {
	case n.Mode() != ModeDevice:
	case mismatch:
		st := n.killSwitchSettings().notApplied()
		n.report.set(func(p *report) { p.killSwitch = st })
	default:
		n.enforceKillSwitch(ctx, killSwitchView{meantUp: meantUp, lan: n.lan(netmap.Section{}), due: due})
	}
}

// dropConnection says whether the connection was meant up.
func (n *Node) dropConnection() bool {
	meantUp := !n.conn.stopped()
	if meantUp {
		logRefused(n.logs.Logger, n.conn.disconnect())
	}
	return meantUp
}

const serverRemovedMsg = "its worker and listeners stop until a map includes it again"

func (n *Node) runServer(ctx context.Context, reg *transport.Registry, maps chan []byte) error {
	level, _ := observability.ParseLevel(n.cfg.LogLevel)
	own := n.state.Trust.SpaceID
	out := &workerOutput{w: logOutput(n.logs)}
	sup, err := supervisor.New(supervisor.Options{
		Isolation:       n.cfg.Isolation,
		Transports:      reg,
		EgressAllowed:   n.cfg.EgressAllowed,
		EgressInterface: n.cfg.EgressInterface,
		Log:             n.logs.With("component", "supervisor"),
		// Only the node owner's space's output goes into the node's log stream,
		// never a guest's (docs/design/security.md "Rules", rule 6).
		Command: []string{"/proc/self/exe", "worker", "-log-level", level.String()},
		Output:  ownerOutput(own, out),
		TakeMap: n.takeWorkersMap,
		Kept: func(space netmap.SpaceID) []byte {
			if space != own {
				return nil
			}
			return n.p2pMemory().Load()
		},
		Keep: func(space netmap.SpaceID, b []byte) {
			if space == own {
				n.p2pMemory().Save(b)
			}
		},
		ProgramUsers: append(programUserIDs(n.cfg.Programs), trialUID),
		NewRoot:      func() (netcfg.Configurator, error) { return n.plat.NewConfigurator(netcfg.OwnerSupervisor) },
	})
	if err != nil {
		return err
	}
	defer func() {
		if err := sup.Close(); err != nil {
			n.logs.Warn("closing the supervisor", "err", err)
		}
	}()
	// Cleared before the supervisor closes (deferred calls run last first).
	n.report.set(func(p *report) { p.workers = sup })
	defer n.report.set(func(p *report) { p.workers, p.dnsUpstreamsRefused = nil, 0 })
	defer runPrograms(ctx, n.cfg.Programs, n.logs.Logger, &n.report, nil, supervisedPrograms{sup.SetProgram})()
	return n.serverSpaces(sup, reg).run(ctx, maps)
}

// takeWorkersMap's error ends the worker: one that hands over what its space never
// signed is broken or taken over, and its restarts' backoff bounds how much of it
// is read.
func (n *Node) takeWorkersMap(space netmap.SpaceID, envelope []byte) error {
	if space != n.state.Trust.SpaceID {
		return errors.New("only the node's own space may replace its map")
	}
	err := n.watcher.save(envelope)
	switch {
	case errors.Is(err, errForeignMap):
		return err
	case errors.Is(err, netmap.ErrNotNewer):
	case err != nil:
		n.logs.Error("a newer map from a peer wasn't saved: this node keeps its map", "err", err)
	}
	return nil
}

func (n *Node) serverSpaces(sup spaceServer, reg *transport.Registry) *serverSpaces {
	return &serverSpaces{
		sup: sup, reg: reg, trust: n.state.Trust,
		iface: n.cfg.Interface, linkOptions: n.cfg.LinkOptions, redialInterval: n.cfg.RedialInterval,
		transportOptions: n.cfg.TransportOptions,
		dns:              n.cfg.DNS, dnsUpstreams: n.cfg.DNSUpstreams, egressAllowed: n.cfg.EgressAllowed,
		exitInterface: n.cfg.EgressInterface != "",
		retryAfter:    RetryAfter, report: &n.report, requests: n.requests, rulesRequests: n.rulesRequests,
		seedDir: n.cfg.seedDir(), log: n.logs.Logger,
		follow: mapFollower{
			log: n.logs.Logger, keys: n.state.Keys, report: &n.report, cur: n.state.Map, section: n.state.Section,
			removedMsg: serverRemovedMsg, mode: ModeServer, allowed: n.cfg.Allowed, leftOut: n.state.leftOut,
		},
		events: n.emit,
	}
}

// ownerOutput leaves a guest space's output in its ring.
func ownerOutput(own netmap.SpaceID, out *workerOutput) func(netmap.SpaceID) io.Writer {
	return func(space netmap.SpaceID) io.Writer {
		if space != own {
			return nil
		}
		return out.forSpace(space)
	}
}

type spaceServer interface {
	SetSpaces([]supervisor.Space) error
	SetListeners([]supervisor.Listener) error
	Egress() supervisor.EgressInfo
	Listeners() []supervisor.ListenerInfo
}

type serverSpaces struct {
	sup              spaceServer
	reg              *transport.Registry
	trust            netmap.Trust
	iface            string
	linkOptions      map[string]path.LinkOptions
	redialInterval   time.Duration
	transportOptions map[string]json.RawMessage
	retryAfter       time.Duration
	// after nil is time.After; tests move a fake clock with it.
	after   func(time.Duration) <-chan time.Time
	log     *slog.Logger
	seedDir string
	// dnsUpstreams empty is the default public resolvers
	// (defaultWorkerUpstreams). An upstream the egress refuses, outside
	// egressAllowed, is not configured.
	dns           bool
	dnsUpstreams  []netip.AddrPort
	egressAllowed []netip.Prefix
	exitInterface bool // DataPlane.exitInterface
	// refusedLogged is the last set of upstreams the egress refused, so
	// they are warned about once per change: apply reruns while
	// listeners fail.
	refusedLogged []netip.AddrPort

	follow mapFollower
	events emitter

	// requests and rulesRequests are a device's: refused.
	report        *report
	requests      <-chan connectRequest
	rulesRequests <-chan rulesRequest
}

// errListeners is SetListeners failing: the other listeners are served,
// the failed ones retried.
type errListeners struct{ error }

func (e errListeners) Unwrap() error { return e.error }

func (s *serverSpaces) apply() error {
	if s.follow.out() {
		// Rejoining with the same refused set warns about it again.
		s.refusedLogged = nil
		s.report.set(func(p *report) { p.dnsUpstreamsRefused = 0 })
		if err := s.sup.SetListeners(nil); err != nil {
			return errListeners{err}
		}
		return s.sup.SetSpaces(nil)
	}
	id := s.follow.cur.Header().SpaceID
	// The worker config's upstream order comes from this snapshot, taken
	// before SetSpaces finds the uplink again.
	e := s.sup.Egress()
	config, err := WorkerConfig{
		Keys: s.follow.keys, Trust: s.trust, Map: s.follow.cur.Bytes(), Allowed: s.follow.allowed, Interface: s.iface,
		LinkOptions: s.linkOptions, RedialInterval: s.redialInterval, TransportOptions: s.transportOptions,
		DNS: s.dns, DNSUpstreams: s.workerUpstreams(e), ExitInterface: s.exitInterface,
	}.Encode()
	if err != nil {
		return err
	}
	inbound, _ := dataplane.AcceptedInbound(s.follow.section, s.reg, transport.SpaceID(id))
	// The seeds are read when the supervisor sends them (a worker's start,
	// a new map), never held here.
	var seeds func() [][]byte
	if dir, header, log := s.seedDir, s.follow.cur.Header().Blobs, s.log; dir != "" && len(header) > 0 {
		seeds = func() [][]byte { return seedBlobs(dir, header, log) }
	}
	allow := s.follow.section.Node.AllowEgress
	space := supervisor.Space{
		ID: id, Config: config, Inbound: inbound.Links, Seeds: seeds,
		Networks: []netip.Prefix{s.follow.section.Node.IPv4Network, s.follow.section.Node.IPv6Network},
		Egress:   supervisor.EgressGrant{IPv4: allow, IPv6: allow}, Dials: dials(s.follow.section, s.reg, s.exitInterface),
	}
	if err := s.sup.SetSpaces([]supervisor.Space{space}); err != nil {
		return fmt.Errorf("serving space %v: %w", id, err)
	}
	ls := make([]supervisor.Listener, 0, len(s.follow.section.Node.Listeners))
	for _, l := range s.publicListeners() {
		ls = append(ls, supervisor.Listener{Transport: l.Transport, Address: netmap.AddrPortString(l.Address), Settings: l.Settings})
	}
	if err := s.sup.SetListeners(ls); err != nil {
		return errListeners{err}
	}
	// Egress is read again for this line: SetSpaces found the uplink again
	// before building the tables.
	s.log.Info("map applied", append(append([]any{"version", s.follow.cur.Header().Version, "listeners", len(ls), "inbound_skipped", len(inbound.Skipped)},
		serverSettings(s.follow.section.Node)...), append(s.egressAttrs(s.sup.Egress()), "blobs", len(s.follow.cur.Header().Blobs))...)...)
	return nil
}

// egressAttrs never name a destination.
func (s *serverSpaces) egressAttrs(e supervisor.EgressInfo) []any {
	if !s.follow.section.Node.AllowEgress {
		return nil
	}
	if e.Uplink == "" {
		s.log.Warn("egress is on but the node has no uplink: the space's internet traffic is dropped", "err", e.Err)
		return []any{"uplink", "none"}
	}
	return []any{"uplink", e.Uplink, "egress_ipv4", onOff(e.IPv4), "egress_ipv6", onOff(e.IPv6)}
}

// dials are the endpoints the section's links dial, and who outside the space helps
// p2p links to open: the worker reaches them out
// of its namespace whatever the egress. A program dials its own.
func dials(section netmap.Section, reg *transport.Registry, exitInterface bool) []supervisor.Dial {
	var out []supervisor.Dial
	for _, l := range section.Links {
		for _, e := range l.Endpoints {
			t, ok := reg.Get(e.Transport)
			if !ok || isProgram(reg, e.Transport) || e.ByExitInterface && !exitInterface || !e.Address.IsValid() || e.Address.Port() == 0 {
				continue
			}
			d := supervisor.Dial{Address: netip.AddrPortFrom(e.Address.Addr().Unmap(), e.Address.Port()), Network: t.Network(), ByExitInterface: e.ByExitInterface}
			if !slices.Contains(out, d) {
				out = append(out, d)
			}
		}
	}
	outside := outsideOf(section)
	for _, a := range outside.STUN {
		out = append(out, supervisor.Dial{Address: a, Network: "udp"})
	}
	for _, r := range outside.NostrRelays {
		if d := (supervisor.Dial{Address: r.Address, Network: "tcp"}); !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// run fails only if the first SetSpaces does; anything else is retried. The
// report shows a map once its serve ended, served or retried.
func (s *serverSpaces) run(ctx context.Context, maps <-chan []byte) error {
	s.report.set(func(p *report) { p.serverRunning = true })
	defer s.report.set(func(p *report) { p.serverRunning, p.serving = false, false })
	s.follow.check()
	var retry <-chan time.Time
	if err := s.apply(); err != nil {
		if !errors.As(err, new(errListeners)) {
			return err
		}
		var in time.Duration
		retry, in = s.retryIn()
		s.log.Warn("opening listeners failed, retrying", "in", in, "err", err)
	}
	// told are the events to tell once the report shows them.
	var told []EventKind
	for {
		s.report.set(func(p *report) {
			p.version, p.removed, p.retrying = s.follow.cur.Header().Version, s.follow.removed, retry != nil
			p.mismatch, p.leftOut, p.serving, p.section = s.follow.mismatch, s.follow.notAllowed(), s.servesMap(), s.follow.section
		})
		for _, kind := range told {
			s.events.emit(kind, s.follow.cur.Header().Version)
		}
		told = nil
		select {
		case <-ctx.Done():
			return nil
		case req := <-s.requests:
			req.done <- ErrServerMode
			continue
		case req := <-s.rulesRequests:
			req.done <- ErrServerMode
			continue
		case <-retry:
		case env, ok := <-maps:
			if !ok {
				maps = nil
				continue
			}
			taken, removed, back := s.follow.take(env)
			if !taken {
				continue
			}
			if removed {
				told = append(told, EventRemovedFromSpace)
			}
			if back {
				s.follow.sayBack()
				told = append(told, EventBackInSpace)
			}
		}
		if err := s.apply(); err != nil {
			var in time.Duration
			retry, in = s.retryIn()
			s.log.Warn("serving the map failed, retrying", "version", s.follow.cur.Header().Version, "in", in, "err", err)
		} else {
			retry = nil
		}
	}
}

// servesMap counts one serving listener as enough: any other failed and is
// retried.
func (s *serverSpaces) servesMap() bool {
	if s.follow.out() {
		return false
	}
	return len(s.publicListeners()) == 0 || len(s.sup.Listeners()) > 0
}

// publicListeners leaves out those of programs, which the worker opens.
func (s *serverSpaces) publicListeners() []netmap.Listener {
	return slices.DeleteFunc(slices.Clone(s.follow.section.Node.Listeners), func(l netmap.Listener) bool { return isProgram(s.reg, l.Transport) })
}

// retryIn draws the wait uniformly from 60% to 140% of retryAfter. A reality
// target whose check failed is checked again only by the first retry after its
// own wait ends (RR66): on a fixed period, those re-checks would all be whole
// periods apart.
func (s *serverSpaces) retryIn() (<-chan time.Time, time.Duration) {
	d := s.retryAfter*3/5 + rand.N(s.retryAfter*4/5+1)
	after := s.after
	if after == nil {
		after = time.After
	}
	return after(d), d.Round(time.Millisecond)
}

func logOutput(l Logs) io.Writer {
	if l.out == nil {
		return io.Discard
	}
	return l.out
}
