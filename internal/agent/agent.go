package agent

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"time"

	"github.com/KucherenkoIvan/go-kernel/observability"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/engine"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/plugins"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/servers"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/meeting"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/meeting/nostr"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// This file binds the use cases' ports, and a data plane's, to the adapters.

var ErrUnsupported = errors.New("agent: unsupported")

// RetryAfter is the wait before a failed Apply, start or listener is retried; a
// server's apply waits a random 60% to 140% of it.
const RetryAfter = engine.RetryAfter

// DataPlane is one space's data plane with what it stands on.
type DataPlane struct {
	// Its Network, View and Tuning are open's.
	engine.DataPlane
	On     WorkerHost
	Device *host.Device // nil in a server's worker
	users  *host.Users
	// Defaults are config.json's, for a data plane with no member.
	Defaults domain.Choices
	report   *report
	tuning   tuning
}

// tuning is the one place a data plane differs in tests: the timing they can't
// wait out and the port and addresses they can't bind. Production leaves it
// zero.
type tuning struct {
	path       path.Options
	retryAfter time.Duration // 0: RetryAfter
	// blobOptions are a worker's; MaxHeld is always blobs.ServerMaxHeldSize.
	blobOptions blobs.Options
	// dnsPort and dnsListen are host.NetworkOptions'.
	dnsPort   uint16
	dnsListen netip.Addr
	// exitDeadline 0 is dataplane.ExitHandshakeDeadline.
	exitDeadline time.Duration
	tableFault   func() error
}

func (dp DataPlane) open() (*engine.Plane, *host.Network) {
	t := dp.tuning
	t.retryAfter = cmp.Or(t.retryAfter, RetryAfter)
	network := host.NewNetwork(host.NetworkOptions{Namespace: dp.On.Namespace, Device: dp.Device, Users: dp.users, EgressInterface: dp.EgressInterface,
		RetryAfter: t.retryAfter, DNSPort: t.dnsPort, DNSListen: t.dnsListen, Log: dp.Log})
	dp.report.set(func(p *report) { p.exitDeadline = cmp.Or(t.exitDeadline, dataplane.ExitHandshakeDeadline) })
	dp.Network, dp.View = network, view{dp}
	dp.Tuning = engine.Tuning{Path: t.path, RetryAfter: t.retryAfter, TableFault: t.tableFault}
	changed := dp.report.changes()
	dp.OnLinks = func() { signal(changed) }
	return engine.New(dp.DataPlane), network
}

// run is for a data plane with no member to ask anything of it.
func (dp DataPlane) run(ctx context.Context) error {
	if dp.Member.Out() {
		return errors.New("agent: a data plane can't start on a map with no section that the node runs")
	}
	plane, _ := dp.open()
	c := &usecases.DeviceCommands{
		MapCommands: usecases.MapCommands{Member: dp.Member, Conn: dp.Conn, SettingsQuery: usecases.SettingsQuery{Defaults: dp.Defaults}, Report: dp.report, Log: dp.Log},
		Plane:       plane, View: plane,
	}
	c.TakeDefaults()
	if dp.Blobs != nil {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go dp.report.keepTelemetry(ctx, dp.Blobs.KeepRecord, dp.Log)
	}
	return plane.Run(ctx, (*usecases.LoopCommands)(c))
}

// view shows a data plane in its node's status.
type view struct{ DataPlane }

func (v view) Show(s engine.Shown) {
	v.report.set(func(p *report) {
		p.show(v.Member, v.Conn)
		p.engine, p.listeners, p.names = s.Engine, s.Listeners, s.Names
		p.retrying, p.noEndpoint, p.layoutFailed = s.Retrying, s.NoEndpoint, s.LayoutFailed
	})
	logRecorded(v.Member, v.Conn, v.Log)
}

func (v view) LayingOut(chosen rules.Local) {
	v.report.set(func(p *report) { p.switching = choiceOf(chosen) })
}

// LaidOut has the failure go with the choice: Show would leave a moment showing this one
// with the previous one's.
func (v view) LaidOut(chosen rules.Local, failed bool) {
	v.report.set(func(p *report) { p.chosen, p.switching, p.layoutFailed = choiceOf(chosen), ruleChoice{}, failed })
}

// machine is a device's ports.Host.
type machine struct {
	host.Machine
	start func(ctx context.Context) (stop func())
	stop  func() // nil: the programs weren't started
}

func (m *machine) RunPrograms(ctx context.Context) {
	if m.stop == nil {
		m.stop = m.start(ctx)
	}
}

// KillSwitchStopNote is logged at a stop and shown in the kill-switch command's
// help (docs/design/security.md, "A stop is not a disconnect").
const KillSwitchStopNote = "a stop leaves the kill switch in place, as a crash does: only the entry nodes (and the local network, where it is allowed) are reachable until the agent runs again; to stop with traffic going direct, `thinkpol quit`; once it is stopped or dead, " + howToRollBack + " removes it"

func (n *Node) runDevice(ctx context.Context, reg *transport.Registry, maps <-chan []byte) error {
	users := host.NewUsers(&n.plat.Device, n.routesAll)
	plane, network := DataPlane{
		DataPlane: engine.DataPlane{
			Keys:        n.state.Keys,
			Maps:        maps,
			Registry:    reg,
			Inbound:     n.deviceInbound(reg, users),
			Interface:   n.cfg.Interface,
			LossRedial:  n.cfg.LossRedial,
			Member:      n.Member,
			Conn:        n.Conn,
			Log:         n.spaceLog(),
			Blobs:       n.blobs,
			DNS:         n.cfg.DNS,
			P2P:         n.p2p,
			Outlet:      n.deviceOutlet(users),
			Turns:       n.turns.queue,
			FollowEvery: n.plat.ReapplyEvery(),
		},
		On: n.plat.WorkerHost, Device: &n.plat.Device, users: users, report: &n.report, tuning: n.tuning,
	}.open()
	killSwitch := host.NewKillSwitch(&n.plat.Device, network, n.logs.Logger)
	defer func() {
		if killSwitch.InPlace() && !n.Conn.Restarts() {
			n.logs.Warn("the agent stops; " + KillSwitchStopNote)
		}
	}()
	m := &machine{Machine: host.Machine{Device: &n.plat.Device, Log: n.logs.Logger}, start: func(ctx context.Context) func() {
		return runPrograms(ctx, n.cfg.Programs, n.logs.Logger, &n.report, users, attachedPrograms{reg})
	}}
	defer func() {
		if m.stop != nil {
			m.stop()
		}
	}()
	n.Plane, n.View, n.KillSwitch, n.Host = plane, plane, killSwitch, m
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go n.report.keepTelemetry(ctx, n.blobs.KeepRecord, n.spaceLog())
	if err := plane.Run(ctx, (*usecases.LoopCommands)(n.DeviceCommands)); err != nil {
		return err
	}
	switch {
	case n.Conn.Restarts() && ctx.Err() != nil:
		return nil // the service was told to stop: its next start goes on from the files
	case n.Conn.Restarts():
		return ErrRestart
	case n.Conn.HasQuit():
		return ErrQuit
	}
	return nil
}

// openLinks makes a device's blobs and p2p links.
func (n *Node) openLinks() {
	log := n.spaceLog()
	n.p2p = engine.NewDeviceP2P(n.state.Keys.WireGuard, log, nostrBoard, n.plat.Ways, n.AsksRouter, n.p2pMemory())
	// Of a binary that kept one space's lists there.
	if err := (folder.Cache{Dir: n.cfg.blobDir(), Log: log}).Prune(nil); err != nil {
		log.Warn("removing lists that nothing uses failed", "err", err)
	}
	n.blobs = blobs.NewOnNet(blobs.Options{Store: folder.Cache{Dir: n.cfg.listsOf(n.state.Trust.SpaceID), Log: log}, Log: log, TakeMap: n.watcher.save,
		Answers: []blobs.Answer{blobs.AnswerMaps, blobs.AnswerNews(n.report.telemetryNow), blobs.AnswerP2P(n.p2p.AnswerAsked)}}, n.plat.BlobNet)
}

func nostrBoard(r netmap.NostrRelay, dial func(ctx context.Context, network, address string) (net.Conn, error)) meeting.Board {
	return nostr.Relay{URL: r.URL, Address: r.Address, Dial: dial}
}

func joinServer(cfg Config, log *slog.Logger, plat *Platform, version string, network engine.JoinNetwork, asksRouter func() bool) *engine.JoinServer {
	ways := &engine.Ways{}
	return &engine.JoinServer{
		Ways: ways,
		Open: func(own netmap.WireGuardPrivateKey) (*engine.P2P, *transport.Registry, error) {
			links := engine.NewDeviceP2P(own, log, nostrBoard, plat.Ways, asksRouter, ways)
			reg, err := plat.Transports(TransportOptions{RoutesAll: func() bool { return false }, Options: cfg.TransportOptions, P2P: links.Transport(), Log: log})
			return links, reg, err
		},
		Network:   network,
		BlobNet:   plat.BlobNet,
		Interface: cfg.Interface, LossRedial: cfg.LossRedial, Links: cfg.Defaults.Links,
		Version: version, MakeCode: join.Code, Log: log,
	}
}

func (n *Node) runServer(ctx context.Context, reg *transport.Registry, maps chan []byte) error {
	host.Machine{Device: &n.plat.Device, Log: n.logs.Logger}.Serve()
	level, _ := observability.ParseLevel(n.cfg.LogLevel)
	own := n.state.Trust.SpaceID
	out := &workerOutput{w: logOutput(n.logs)}
	sup, err := supervisor.New(supervisor.Options{
		Isolation:  n.cfg.Isolation,
		Transports: reg, TransportOptions: n.cfg.TransportOptions,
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
		ProgramUsers: plugins.Users(len(n.cfg.Programs)),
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
	n.report.set(func(p *report) { p.workers = servers.Reporter{Of: sup} })
	defer n.report.set(func(p *report) { p.workers, p.dnsUpstreamsRefused = nil, 0 })
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go n.report.tellWorker(ctx, own, func(problems []byte) { sup.TellProblems(own, problems) })
	defer runPrograms(ctx, n.cfg.Programs, n.logs.Logger, &n.report, nil, supervisedPrograms{sup.SetProgram})()
	return n.serverSpaces(sup, reg).Run(ctx, maps)
}

func (n *Node) serverSpaces(sup servers.Supervisor, reg *transport.Registry) *servers.Spaces {
	return &servers.Spaces{
		Supervisor: sup, Commands: &n.MapCommands, View: serverView{n}, Registry: reg,
		Keys: n.state.Keys, Trust: n.state.Trust, Allowed: n.cfg.Allowed,
		Interface: n.cfg.Interface, LossRedial: n.cfg.LossRedial, TransportOptions: n.cfg.TransportOptions,
		DNS: n.cfg.DNS, DNSUpstreams: n.cfg.DNSUpstreams, EgressAllowed: n.cfg.EgressAllowed, EgressInterface: n.cfg.EgressInterface != "",
		Seeds: n.cfg.folder().ReadSeeds, RetryAfter: RetryAfter, After: time.After, Log: n.logs.Logger,
	}
}

// serverView shows a server in its node's status.
type serverView struct{ *Node }

func (v serverView) ShowConnection() { v.showConnection() }

func (v serverView) Show(retrying bool) {
	v.report.set(func(p *report) {
		p.show(v.Member, v.Conn)
		p.retrying = retrying
	})
	logRecorded(v.Member, v.Conn, v.logs.Logger)
}

func (v serverView) UpstreamsRefused(n int) {
	v.report.set(func(p *report) { p.dnsUpstreamsRefused = n })
}
