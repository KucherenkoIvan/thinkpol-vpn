package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/KucherenkoIvan/go-kernel/app"
	"github.com/KucherenkoIvan/go-kernel/observability"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Node is a node ready to run: its configuration and state are read and checked,
// nothing on the host is touched yet.
type Node struct {
	// What the member asks of a device. A node that runs closed off has it too, and
	// refuses.
	*usecases.DeviceCommands

	cfg   Config
	state State
	// watcher and a device's blobs and p2p are set by Adapters (openMaps).
	watcher *mapWatcher
	blobs   *blobs.Service
	p2p     *p2pLinks
	logs    Logs
	plat    Platform
	// firstOfBoot: this boot has no record yet, so the start records its choice, and a
	// restart in this boot follows it whatever the configuration says by then.
	firstOfBoot bool

	report      report
	subscribers []func(Event)
	turns       turns
	// runner is a device's; its data plane is down until the map has a place for the
	// node.
	runner     *runner
	tuning     tuning
	crashTrace *CrashTrace
	// ks is used only on the node's goroutine.
	ks killSwitchKeeper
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
	member, err := newMembership(st.Map, st.Keys, cfg.ClosedOff(), cfg.Allowed)
	if err != nil {
		return nil, err
	}
	for _, name := range st.Unexpected {
		logs.Warn("something that isn't the node's is in its directories; it is not used", "entry", name)
	}
	if st.OwnMapUnused {
		logs.Warn("space/map.bin is not used: the map comes from elsewhere", "map", cfg.MapPath())
	}
	if plat.ConnectRecord == nil {
		return nil, errors.New("agent: the platform keeps no connect record")
	}
	n := &Node{
		cfg: cfg, state: st, logs: logs, plat: plat, turns: newTurns(), runner: &runner{},
		ks: killSwitchKeeper{newKS: plat.NewKillSwitch, every: plat.reapplyEvery(), log: logs.Logger},
	}
	n.DeviceCommands = &usecases.DeviceCommands{
		MapCommands: usecases.MapCommands{Member: member, Conn: domain.NewConnection(cfg.ClosedOff(), member.Out()), Report: &n.report, Log: n.spaceLog()},
		Turns:       n.turns, Choices: st.choices, Defaults: cfg.Defaults,
		Plane: n.runner, KillSwitch: n.runner, Host: n, View: n.runner,
	}
	n.runner.commands = n.DeviceCommands
	if keepsConnect(cfg) {
		n.Record = plat.ConnectRecord
	}
	chosen := n.settings()
	n.report = report{isolation: cfg.Isolation, space: st.Trust.SpaceID}
	n.report.show(n.Member, n.Conn)
	n.report.conn = ConnectionStopped // nothing runs yet
	n.report.Took(chosen)
	if !cfg.ClosedOff() {
		n.report.Chose(st.choices.Get(), chosen)
		n.report.killSwitch = n.killSwitchNotApplied()
	}
	return n, nil
}

// restore must run under the host lock.
func (n *Node) restore() {
	if n.closedOff() {
		return // always meant to be up; shown once its server runs
	}
	n.firstOfBoot = n.Restore(n.cfg.Connect)
	n.showConnection()
}

func (n *Node) showConnection() { n.report.set(func(p *report) { p.conn = n.Conn.State() }) }

func keepsConnect(cfg Config) bool { return cfg.Service }

// PrepareService writes config.json where there is none and init's flags were
// given, and returns whether the service is installed for a node that runs closed
// off. One in container isolation is an error: the host's service manager never runs it in
// that container, so every start would be refused. The file is written last,
// once everything about it was checked; note says what became of the flags.
func PrepareService(at Config, init *ConfigInit) (closedOff bool, note string, err error) {
	path := at.ConfigPath
	cfg, err := readOwnerSettings(at)
	var file []byte
	switch {
	case init.given() && (cfg.builtin || errors.As(err, new(noConfigError))):
		var written Config
		file, written, err = init.file()
		cfg.Isolation = written.Isolation
		note = "wrote " + path
	case init.given():
		note = "warning: " + path + " is there already: -mode, -isolation, -allow and -transports are for a new one, and weren't used"
	}
	if err != nil {
		return false, "", err
	}
	if cfg.Isolation == supervisor.IsolationContainer {
		return false, "", &ConfigError{Err: fmt.Errorf("%s: key %q: container is for a node that a container runs, not the host's service manager: "+
			`set "isolation": "supervisor" (for a new file, -isolation supervisor)`, path, "isolation")}
	}
	if OutsideSpace(cfg) {
		note = strings.TrimPrefix(note+"\nin no space yet: thinkpol join <join link> joins one", "\n")
	} else if _, err := LoadState(cfg); err != nil {
		return false, "", err
	}
	if file != nil {
		if err := createConfigFile(path, file); err != nil {
			return false, "", err
		}
	}
	return cfg.ClosedOff(), note, nil
}

func knownNotClosedOff(cfg Config) bool {
	cfg, err := readOwnerSettings(cfg)
	return err == nil && !cfg.ClosedOff()
}

func (n *Node) Status() Status { return n.report.status() }

var (
	// ErrSplitTunnelNotEnforced is a choice whose layout failed before the router took
	// it: the router keeps the one it had until a retry lays the new one out.
	ErrSplitTunnelNotEnforced = errors.New("agent: split tunnel stored, but not enforced yet")
	// ErrSplitTunnelIncomplete is a choice the router enforces, the rest of whose
	// layout (an exit node's device, the OS routing table) failed and is retried.
	ErrSplitTunnelIncomplete = errors.New("agent: split tunnel enforced, but laying out the rest of it failed")
)

// settings are what the device runs with.
func (n *Node) settings() domain.Settings { return domain.Settle(n.Choices.Get(), n.Defaults) }

func (n *Node) closedOff() bool { return n.cfg.ClosedOff() }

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
	if n.closedOff() {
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
	return n.closedOff() || n.settings().Mode != domain.ModeLAN
}

func (n *Node) State() State { return n.state }

// Adapters are the map watcher and the node, for the caller to run with
// go-kernel's app.Run next to its own. A clean stop leaves no interface, route,
// namespace or nftables table behind. reload (SIGHUP) makes the watcher read the
// map file at once. Adapters takes the host's agent lock, held until the node
// adapter returns, or the process ends. Call it once.
func (n *Node) Adapters(reload <-chan os.Signal) ([]app.Adapter, error) {
	if err := Supported(n.closedOff()); err != nil {
		return nil, err
	}
	// One node agent per host, taken before anything of this node (or the
	// caller's adapters) touches the host: a second agent would undo the
	// first's routes and resolver configuration with run's cleanups.
	unlock, err := n.plat.LockHost()
	if err != nil {
		return nil, err
	}
	if err := n.cfg.folder().RemoveJoinRecord(); err != nil {
		n.logs.Warn("the link this machine joined by is still on disk", "err", err)
	}
	n.restore()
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
// kill switch keeps the local network shut.
func (n *Node) asksRouter() bool {
	return n.killSwitchSettings().AllowsRouter()
}

// openMaps sets the watcher and a device's blobs and p2p links: a server's are its
// workers'.
func (n *Node) openMaps(reload <-chan os.Signal) {
	poll := n.plat.MapPoll
	if poll == 0 {
		poll = mapPoll
	}
	n.watcher = &mapWatcher{file: n.state.mapFile, interval: poll, reload: reload, log: n.logs.Logger, keys: n.state.Keys, newest: n.state.Map}
	if !n.closedOff() {
		log := n.spaceLog()
		n.p2p = deviceP2PLinks(n.state.Keys.WireGuard, log, n.asksRouter, n.p2pMemory())
		n.blobs = blobs.NewOnNet(blobs.Options{Store: folder.Cache{Dir: n.cfg.blobDir(), Log: log}, Log: log, TakeMap: n.watcher.save,
			Answers: []blobs.Answer{blobs.AnswerP2P(n.p2p.answerAsked)}}, n.plat.BlobNet)
	}
}

func (n *Node) p2pMemory() p2p.Memory {
	return folder.LinkMemory{Folder: n.cfg.folder(), Log: n.logs.Logger}
}

func (n *Node) spaceLog() *slog.Logger { return n.logs.With("space", n.state.Trust.SpaceID.String()) }

func (n *Node) run(ctx context.Context, reg *transport.Registry, maps chan []byte) error {
	defer close(n.turns.stopped)
	defer n.ks.warnLeftInPlace()
	defer func() { n.Conn.End(); n.showConnection() }()
	h := n.Member.Map().Header()
	n.logs.Info("starting", "isolation", cmp.Or(string(n.cfg.Isolation), "none"), "space", h.SpaceID, "node", n.state.Keys.ID, "version", h.Version, "map", n.cfg.MapPath())
	if n.firstOfBoot {
		n.RecordTaken()
	}
	if !n.routesAll() {
		n.logs.Info("mode lan: the route table takes the other nodes' overlay addresses alone, and everything else but the links follows the system's routing (another VPN's too); the space's rules, chains and the split tunnel don't apply, names outside the space resolve direct, the kill switch isn't applied, and there is no IPv6 leak guard",
			"kill_switch", onOff(n.killSwitchSettings().On))
	}
	if n.closedOff() {
		n.takeServerHost()
		return n.runServer(ctx, reg, maps)
	}
	users := newProgramUsers(n.cfg, n.plat.DeviceHost, n.routesAll)
	if err := n.runner.init(n.dataPlane(reg, maps, users)); err != nil {
		return err
	}
	if n.takeHost(ctx) {
		defer runPrograms(ctx, n.cfg.Programs, n.logs.Logger, &n.report, users, attachedPrograms{reg})()
		if err := n.runner.run(ctx); err != nil {
			return err
		}
	}
	if n.Conn.HasQuit() {
		return ErrQuit
	}
	return nil
}

func (n *Node) dataPlane(reg *transport.Registry, maps <-chan []byte, users *programUsers) DataPlane {
	chosen := n.settings()
	return DataPlane{
		Keys:           n.state.Keys,
		Maps:           maps,
		Registry:       reg,
		Inbound:        DirectInbound(reg),
		Interface:      n.cfg.Interface,
		LinkOptions:    n.cfg.LinkOptions,
		RedialInterval: n.cfg.RedialInterval,
		Log:            n.spaceLog(),
		Blobs:          n.blobs,
		DNS:            n.cfg.DNS,
		DNSUpstreams:   n.cfg.DNSUpstreams,
		RouteTable:     true,
		Namespace:      n.plat.WorkerHost,
		Device:         &n.plat.DeviceHost,

		Rules:      chosen.Rules,
		Transports: chosen.Transports,
		Mode:       routetable.Mode(chosen.Mode),

		report:         &n.report,
		membership:     n.Member,
		conn:           n.Conn,
		turns:          n.turns.queue,
		events:         n.emit,
		killSwitch:     n.enforceKillSwitch,
		dropKillSwitch: n.dropKillSwitch,
		localNetwork:   n.localNetwork,
		programUsers:   users,
		p2p:            n.p2p,
		tuning:         n.tuning,
	}
}

// takeHost puts back what an earlier run left on the host and waits for a map
// with a section the node runs; false once ctx ends or the member quit.
func (n *Node) takeHost(ctx context.Context) bool {
	leave := n.Member.KeepsHostAsFound()
	// The kill switch is narrowed first: until then a crashed run's lets
	// out what it let out connected (on macOS DNS to the direct upstreams
	// from any socket), and restoring the host points the OS at them.
	clean := func() {
		_ = n.runner.Follow(ctx, false)
		n.restoreHost()
	}
	if !leave {
		clean()
	}
	if n.Member.Out() && !n.awaitSection(ctx) {
		return false
	}
	if leave {
		clean()
	}
	return true
}

// takeServerHost also removes the kill switch that a device run on the host left: it would
// refuse the server's traffic but to the entry nodes.
func (n *Node) takeServerHost() {
	if n.plat.NewKillSwitch != nil {
		if ks := n.plat.NewKillSwitch(); ks != nil {
			if err := ks.Close(); err != nil {
				n.logs.Error("a device run's kill switch is still in place and refuses the server's traffic; thinkpol service uninstall removes it", "err", err)
			}
		}
	}
	n.restoreHost()
}

func (n *Node) restoreHost() {
	if !n.closedOff() && n.Conn.State() != ConnectionStarting {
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

// awaitSection follows the space's maps until one gives the device a section it
// runs (true), or ctx ends or the member quits (false). A device removed while it
// was down waits here instead of failing, which under a service manager would only
// restart it over and over.
func (n *Node) awaitSection(ctx context.Context) bool {
	reapply := time.NewTicker(n.plat.reapplyEvery())
	defer reapply.Stop()
	n.runner.Show()
	for n.Member.Out() {
		select {
		case <-ctx.Done():
			n.runner.shutdown()
			return false
		case <-reapply.C:
			_ = n.runner.Follow(ctx, false)
		case t := <-n.turns.queue:
			t.done <- t.do(ctx)
			if n.Conn.HasQuit() {
				return false
			}
		case env, ok := <-n.runner.maps:
			if !ok {
				n.runner.maps = nil
				continue
			}
			if _, taken := n.Take(env); taken && n.Member.Out() {
				// Before the status shows what the map made of the node.
				_ = n.runner.Follow(ctx, false)
			}
			n.runner.Show()
		}
	}
	return true
}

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
		egressInterface: n.cfg.EgressInterface != "",
		retryAfter:      RetryAfter, report: &n.report,
		seeds: n.cfg.folder().ReadSeeds, log: n.logs.Logger,
		keys: n.state.Keys, allowed: n.cfg.Allowed, maps: n.MapCommands, events: n.emit,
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
	after func(time.Duration) <-chan time.Time
	log   *slog.Logger
	seeds func([]netmap.BlobRef, *slog.Logger) [][]byte
	// dnsUpstreams empty is the default public resolvers
	// (defaultWorkerUpstreams). An upstream the egress refuses, outside
	// egressAllowed, is not configured.
	dns             bool
	dnsUpstreams    []netip.AddrPort
	egressAllowed   []netip.Prefix
	egressInterface bool // DataPlane.egressInterface
	// refusedLogged is the last set of upstreams the egress refused, so
	// they are warned about once per change: apply reruns while
	// listeners fail.
	refusedLogged []netip.AddrPort

	keys    NodeKeys
	allowed Allowed
	maps    usecases.MapCommands
	events  emitter
	report  *report
}

// errListeners is SetListeners failing: the other listeners are served,
// the failed ones retried.
type errListeners struct{ error }

func (e errListeners) Unwrap() error { return e.error }

func (s *serverSpaces) apply() error {
	if s.maps.Member.Out() {
		// Rejoining with the same refused set warns about it again.
		s.refusedLogged = nil
		s.report.set(func(p *report) { p.dnsUpstreamsRefused = 0 })
		if err := s.sup.SetListeners(nil); err != nil {
			return errListeners{err}
		}
		return s.sup.SetSpaces(nil)
	}
	id := s.maps.Member.Map().Header().SpaceID
	// The worker config's upstream order comes from this snapshot, taken
	// before SetSpaces finds the uplink again.
	e := s.sup.Egress()
	config, err := WorkerConfig{
		Keys: s.keys, Trust: s.trust, Map: s.maps.Member.Map().Bytes(), Allowed: s.allowed, Interface: s.iface,
		LinkOptions: s.linkOptions, RedialInterval: s.redialInterval, TransportOptions: s.transportOptions,
		DNS: s.dns, DNSUpstreams: s.workerUpstreams(e), EgressInterface: s.egressInterface,
	}.Encode()
	if err != nil {
		return err
	}
	inbound, _ := dataplane.AcceptedInbound(s.maps.Member.Section(), s.reg, transport.SpaceID(id))
	// The seeds are read when the supervisor sends them (a worker's start,
	// a new map), never held here.
	var seeds func() [][]byte
	if read, header, log := s.seeds, s.maps.Member.Map().Header().Blobs, s.log; read != nil && len(header) > 0 {
		seeds = func() [][]byte { return read(header, log) }
	}
	allow := s.maps.Member.Section().Node.Egress
	space := supervisor.Space{
		ID: id, Config: config, Inbound: inbound.Links, Seeds: seeds,
		Networks: []netip.Prefix{s.maps.Member.Section().Node.IPv4Network, s.maps.Member.Section().Node.IPv6Network},
		Egress:   supervisor.EgressGrant{IPv4: allow, IPv6: allow}, Dials: workerDials(s.maps.Member.Section(), s.reg, s.egressInterface),
	}
	if err := s.sup.SetSpaces([]supervisor.Space{space}); err != nil {
		return fmt.Errorf("serving space %v: %w", id, err)
	}
	ls := make([]supervisor.Listener, 0, len(s.maps.Member.Section().Node.Listeners))
	for _, l := range s.publicListeners() {
		ls = append(ls, supervisor.Listener{Transport: l.Transport, Address: netmap.AddrPortString(l.Address), Settings: l.Settings})
	}
	if err := s.sup.SetListeners(ls); err != nil {
		return errListeners{err}
	}
	// Egress is read again for this line: SetSpaces found the uplink again
	// before building the tables.
	s.log.Info("map applied", append(append([]any{"version", s.maps.Member.Map().Header().Version, "listeners", len(ls), "inbound_skipped", len(inbound.Skipped)},
		switchAttrs(s.maps.Member.Section().Node)...), append(s.egressAttrs(s.sup.Egress()), "blobs", len(s.maps.Member.Map().Header().Blobs))...)...)
	return nil
}

// egressAttrs never name a destination.
func (s *serverSpaces) egressAttrs(e supervisor.EgressInfo) []any {
	if !s.maps.Member.Section().Node.Egress {
		return nil
	}
	if e.Uplink == "" {
		s.log.Warn("egress is on but the node has no uplink: the space's internet traffic is dropped", "err", e.Err)
		return []any{"uplink", "none"}
	}
	return []any{"uplink", e.Uplink, "egress_ipv4", onOff(e.IPv4), "egress_ipv6", onOff(e.IPv6)}
}

// workerDials are the endpoints of the section's links, and who outside the space helps
// p2p links to open: the worker reaches them out of its namespace whatever the egress.
func workerDials(section netmap.Section, reg *transport.Registry, egressInterface bool) []supervisor.Dial {
	var out []supervisor.Dial
	for _, e := range dataplane.DialedEndpoints(section, reg, egressInterface) {
		out = append(out, supervisor.Dial{Address: e.Address, Network: e.Network, ByEgressInterface: e.ByEgressInterface})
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
	show := func() { s.report.set(func(p *report) { p.conn = s.maps.Conn.State() }) }
	show()
	defer func() { s.maps.Conn.End(); show() }()
	var retry <-chan time.Time
	if err := s.apply(); err != nil {
		if !errors.As(err, new(errListeners)) {
			return err
		}
		var in time.Duration
		retry, in = s.retryIn()
		s.log.Warn("opening listeners failed, retrying", "in", in, "err", err)
	}
	for {
		s.maps.Served(s.servesMap())
		s.report.set(func(p *report) {
			p.show(s.maps.Member, s.maps.Conn)
			p.retrying = retry != nil
		})
		tellRecorded(s.maps.Member, s.maps.Conn, s.log, s.events)
		select {
		case <-ctx.Done():
			return nil
		case <-retry:
		case env, ok := <-maps:
			if !ok {
				maps = nil
				continue
			}
			if _, taken := s.maps.Take(env); !taken { // every step is an apply here
				continue
			}
		}
		if err := s.apply(); err != nil {
			var in time.Duration
			retry, in = s.retryIn()
			s.log.Warn("serving the map failed, retrying", "version", s.maps.Member.Map().Header().Version, "in", in, "err", err)
		} else {
			retry = nil
		}
	}
}

// servesMap counts one serving listener as enough: any other failed and is
// retried.
func (s *serverSpaces) servesMap() bool {
	return len(s.publicListeners()) == 0 || len(s.sup.Listeners()) > 0
}

// publicListeners leaves out those of programs, which the worker opens.
func (s *serverSpaces) publicListeners() []netmap.Listener {
	return slices.DeleteFunc(slices.Clone(s.maps.Member.Section().Node.Listeners), func(l netmap.Listener) bool { return isProgram(s.reg, l.Transport) })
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
