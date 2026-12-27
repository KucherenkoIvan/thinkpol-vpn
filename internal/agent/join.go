package agent

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/KucherenkoIvan/go-kernel/app"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/tun"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

var (
	// ErrJoined ends a Newcomer's adapter: the machine is in a space now.
	ErrJoined  = errors.New("agent: joined a space")
	ErrNoSpace = errors.New("agent: this machine is in no space")
)

const (
	// firstMapWait is for one approval; then the server is asked again, whose
	// answer may be another by now.
	firstMapWait  = 2 * time.Minute
	firstMapRetry = 2 * time.Second
)

// outsideSpace goes by the files. With -no-config, or no local API to get a link by, the
// node must have its space.
func (c Config) outsideSpace() bool {
	return c.DataDir != "" && !c.NoConfig && c.APISocket != "" && c.folder().OutsideSpace()
}

// OutsideSpace: cfg is a device's that is in no space yet, for a [Newcomer] to run.
func OutsideSpace(cfg Config) bool {
	return !cfg.ClosedOff() && cfg.outsideSpace()
}

// AwaitsMap: cfg's node has its keys and no map yet, as a machine set up over SSH until
// the admin first publishes it. Nothing of it listens or touches the host until then.
func AwaitsMap(cfg Config) bool { return !OutsideSpace(cfg) && cfg.folder().AwaitsMap() }

// Newcomer runs a machine that is in no space (doc.go, "Joining a space").
type Newcomer struct {
	*usecases.JoinCommands
	// none answers what a node without a data plane answers.
	none   *Node
	server *joinServer
}

// PrepareNewcomer's version is this binary's, told to the admin.
func PrepareNewcomer(cfg Config, logs Logs, plat Platform, version string) (*Newcomer, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	cfg.DataDir = filepath.Clean(cfg.DataDir)
	if logs.Logger == nil {
		logs.Logger = slog.New(slog.DiscardHandler)
	}
	none := &Node{cfg: cfg, logs: logs, plat: plat, report: report{isolation: cfg.Isolation, mode: routetable.Mode(domain.Settle(domain.Choices{}, cfg.Defaults, domain.Choices{}).Mode)}}
	server := &joinServer{none: none, version: version, code: join.Code}
	n := &Newcomer{none: none, server: server, JoinCommands: &usecases.JoinCommands{Joins: joinFiles{cfg.folder(), none}, Server: server, Log: logs.Logger}}
	n.none.report.killSwitch = KillSwitchStatus{Error: KillSwitchNotApplied}
	n.none.report.programsIdle(cfg.Programs)
	r, err := cfg.folder().JoinRecord()
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		err = n.Resume(r)
	}
	if err != nil {
		return nil, &ConfigError{Err: fmt.Errorf("%s: %w; remove it, and join with a new join link", filepath.Join(cfg.DataDir, folder.JoinFile), err)}
	}
	return n, nil
}

// Adapters takes the host's agent lock, as [Node.Adapters] does. The adapter
// returns ErrJoined once a [Node] can take over from the files.
func (n *Newcomer) Adapters() ([]app.Adapter, error) {
	if err := Supported(false); err != nil {
		return nil, err
	}
	unlock, err := n.none.plat.LockHost()
	if err != nil {
		return nil, err
	}
	return []app.Adapter{{Name: "newcomer", Run: func(ctx context.Context) error {
		defer unlock()
		return n.run(ctx)
	}}}, nil
}

func (n *Newcomer) run(ctx context.Context) error {
	n.none.logs.Info("this machine is in no space: `thinkpol join <join link>` joins one")
	switch joined, quit := n.Run(ctx); {
	case quit:
		return ErrQuit
	case joined:
		return ErrJoined
	}
	return nil
}

// joinServer reaches the server from a machine that has no map.
type joinServer struct {
	none    *Node
	version string
	code    func(netmap.SpaceID, []byte, netmap.WireGuardKey, netmap.NodePublicKey) string
}

func (s *joinServer) transports() (*transport.Registry, error) {
	return s.none.plat.Transports(TransportOptions{RoutesAll: func() bool { return false }, Options: s.none.cfg.TransportOptions, Log: s.none.logs.Logger})
}

// routeTo gives a Mac's link to the server the route it needs beside another VPN
// (routetable's doc.go, "The links' sockets").
func (s *joinServer) routeTo(ctx context.Context, server netmap.Endpoint) (forget func(), err error) {
	if runtime.GOOS != "darwin" || !server.Address.IsValid() {
		return func() {}, nil
	}
	rt, err := s.none.plat.NewRouteTable(s.none.logs.Logger, nil)
	if err != nil {
		return nil, err
	}
	forget = func() { _ = rt.Close() }
	w := routetable.Want{Mode: routetable.ModeLAN, TUN: tun.DefaultName, Bypass: []netip.Addr{server.Address.Addr()}}
	if err := rt.Enforce(ctx, w); err != nil {
		forget()
		return nil, err
	}
	return forget, nil
}

func (s *joinServer) Ask(ctx context.Context, link join.Link, r domain.JoinRecord, news chan<- ports.JoinNews) error {
	err := s.ask(ctx, link, r, news)
	if err != nil {
		err = errors.New(path.RedactError(err))
	}
	return err
}

func (s *joinServer) ask(ctx context.Context, link join.Link, r domain.JoinRecord, news chan<- ports.JoinNews) error {
	ask, err := askOf(link, r, s.version)
	if err != nil {
		return err
	}
	reg, err := s.transports()
	if err != nil {
		return err
	}
	tr, ok := reg.Get(link.Server.Transport)
	if !ok {
		return fmt.Errorf("no transport %s", link.Server.Transport)
	}
	if reg, err = transport.NewRegistry(watchedTransport{tr, news}); err != nil {
		return err
	}
	forget, err := s.routeTo(ctx, link.Server)
	if err != nil {
		return err
	}
	defer forget() // FirstMap has a route table of its own
	opts := s.none.tuning.path
	opts.Log, opts.Links = s.none.logs.Logger, linkOptions(s.none.cfg.LossRedial, s.none.cfg.Defaults.Links)
	return dataplane.AskToJoin(ctx, reg, link, ask, opts, func(a join.Answer) {
		select {
		case news <- ports.JoinNews{Answer: &a}:
		case <-ctx.Done():
		}
	})
}

func (s *joinServer) Code(link join.Link, r domain.JoinRecord) string {
	return s.code(link.Space, link.Server.Credential, r.WireGuard.Public(), r.Map.Public())
}

func askOf(link join.Link, machine domain.JoinRecord, version string) (join.Ask, error) {
	r := join.Request{
		WireGuardKey: machine.WireGuard.Public(), MapKey: machine.Map.Public(), Name: machine.Name,
		System: runtime.GOOS + "/" + runtime.GOARCH, Version: version, LAN: machine.LAN, Tunnel: machine.Tunnel,
	}
	r.Host, _ = os.Hostname()
	sealed, err := r.Seal(link.Admin)
	if err != nil {
		return join.Ask{}, err
	}
	return join.Ask{Machine: join.MachineTag(r.WireGuardKey), Sealed: [join.SealedSize]byte(sealed)}, nil
}

// watchedTransport tells how each dial went.
type watchedTransport struct {
	transport.Transport
	news chan<- ports.JoinNews
}

func (t watchedTransport) Dialer() transport.Dialer {
	return watchedDialer{t.Transport.Dialer(), t.news}
}

type watchedDialer struct {
	transport.Dialer
	news chan<- ports.JoinNews
}

func (d watchedDialer) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	l, err := d.Dialer.Dial(ctx, endpoint, cfg)
	select {
	case d.news <- ports.JoinNews{Refused: errors.Is(err, transport.ErrRefused)}:
	default:
	}
	return l, err
}

func (s *joinServer) FirstMap(ctx context.Context, l join.Link, r domain.JoinRecord, a join.Approval) (*netmap.Map, error) {
	m, err := s.firstMap(ctx, l, NodeKeys{ID: a.Node, Map: r.Map, WireGuard: r.WireGuard}, a)
	if err != nil {
		return nil, errors.New(path.RedactError(err))
	}
	return m, nil
}

// firstMap opens a tunnel to the link's server and to nothing else, and fetches
// the map through it: the link's key signed the map, or it isn't taken.
func (s *joinServer) firstMap(ctx context.Context, l join.Link, keys NodeKeys, a join.Approval) (*netmap.Map, error) {
	reg, err := s.transports()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, firstMapWait)
	defer cancel()
	none := s.none
	r := &runner{dp: DataPlane{
		Keys: keys, Registry: reg, Interface: none.cfg.Interface, LossRedial: none.cfg.LossRedial, Log: none.logs.Logger,
		RouteTable: true, Namespace: none.plat.WorkerHost, Device: &none.plat.DeviceHost,
		tuning: none.tuning,
	}, settings: domain.Settings{Mode: domain.ModeLAN, Links: none.cfg.Defaults.Links}}
	if r.dp.Interface == "" {
		r.dp.Interface = tun.DefaultName
	}
	var undo undoStack
	ports, err := r.openPorts(&undo)
	if err != nil {
		undo.run()
		return nil, err
	}
	ec := r.engineConfig(ports, nil)
	ec.Space = transport.SpaceID(l.Space)
	engine, err := dataplane.NewEngine(ec)
	if err != nil {
		undo.run()
		return nil, err
	}
	defer func() { _ = engine.Close() }()
	section := netmap.Section{
		Node: netmap.NodeSettings{ID: a.Node, Switches: netmap.Switches{LAN: true, Tunnel: true}, IPv4: a.IPv4.Addr(), IPv6: a.IPv6.Addr(),
			IPv4Network: a.IPv4.Masked(), IPv6Network: a.IPv6.Masked()},
		Links: []netmap.Link{{Peer: a.Server, Endpoints: []netmap.Endpoint{l.Server}}},
		Peers: []netmap.Peer{{ID: a.Server, WireGuardKey: a.ServerKey, Addresses: a.ServerAddresses, Paths: []netmap.Path{{FirstHop: a.Server}}}},
	}
	if err := engine.Apply(ctx, section); err != nil {
		return nil, err
	}
	local := []netip.Addr{section.Node.IPv4}
	if engine.Status().IPv6 {
		local = append(local, section.Node.IPv6)
	}
	service := blobs.NewOnNet(blobs.Options{Log: none.logs.Logger}, none.plat.BlobNet)
	for {
		envelope, err := service.FirstMap(ctx, engine.TUNName(), local, blobs.Peer{ID: a.Server, Addrs: a.ServerAddresses})
		if err == nil {
			m, _, err := openMap(envelope, netmap.Trust{SpaceID: l.Space, SigningKey: l.SigningKey}, keys)
			return m, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(firstMapRetry/2 + rand.N(firstMapRetry)): //nolint:gosec // spread, not a secret
		}
	}
}

type joinFiles struct {
	folder.Folder
	none *Node
}

func (f joinFiles) Transports() []string {
	if f.none.cfg.builtin {
		return nil
	}
	return append([]string{}, f.none.cfg.Allowed.Transports...) // a config.json that is there stays as its owner wrote it
}

func (f joinFiles) Save(j *domain.Joining) error { return f.SaveJoinRecord(j.Record()) }

func (f joinFiles) MakeNode(j *domain.Joining, node netmap.NodeID, m *netmap.Map) error {
	cfg, log, r := f.none.cfg, f.none.logs, j.Record()
	if err := writeJoinedConfig(cfg.ConfigPath, r.Tunnel); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	choices, err := f.Choices()
	if err != nil {
		return err
	}
	if err := choices.Change(r.Choices()); err != nil {
		return err
	}
	if keepsConnect(cfg) {
		if err := f.none.plat.ConnectRecord.Save(true); err != nil {
			log.Error("this machine joins its space disconnected: thinkpol connect connects it", "err", err)
		}
	}
	if err := f.Folder.Save(folder.Space{Keys: NodeKeys{ID: node, Map: r.Map, WireGuard: r.WireGuard}, Trust: m.Trust(), Map: m.Bytes()}); err != nil {
		return err
	}
	if err := f.RemoveJoinRecord(); err != nil {
		log.Warn("the link this machine joined by is still on disk; the next start removes it", "err", err)
	}
	return nil
}

func writeJoinedConfig(path string, tunnel bool) error {
	fs := flag.NewFlagSet("", flag.ContinueOnError)
	init := BindInitFlags(fs)
	mode := domain.ModeLAN
	if tunnel {
		mode = domain.ModeTunnel
	}
	if err := fs.Set("mode", string(mode)); err != nil {
		return err
	}
	return InitConfig(path, init)
}

func (n *Newcomer) KeepLastRun(ct *CrashTrace) error { return n.none.KeepLastRun(ct) }

func (n *Newcomer) Status() Status { return n.inNoSpace(n.none.Status()) }

func (n *Newcomer) inNoSpace(st Status) Status {
	p, _, err := n.JoinProgress()
	st.NoSpace, st.Joining = true, err == nil && !p.State.Final()
	return st
}

func (n *Newcomer) Diagnose(ctx context.Context, withHostParts bool) Diagnostics {
	d := n.none.Diagnose(ctx, withHostParts)
	d.Status = n.inNoSpace(d.Status)
	return d
}

func (*Newcomer) Connect(context.Context) error                { return ErrNoSpace }
func (*Newcomer) Disconnect(context.Context) error             { return ErrNoSpace }
func (*Newcomer) SetSplitTunnel(context.Context, string) error { return ErrNoSpace }
func (*Newcomer) SetExit(context.Context, string) error        { return ErrNoSpace }
func (*Newcomer) SetTransports(context.Context, netmap.NodeID, TransportChoice) error {
	return ErrNoSpace
}
func (*Newcomer) SetConnectOnBoot(bool) error                          { return ErrNoSpace }
func (*Newcomer) SetKillSwitch(context.Context, bool) error            { return ErrNoSpace }
func (*Newcomer) SetAllowLocalNetwork(context.Context, bool) error     { return ErrNoSpace }
func (*Newcomer) SetMode(context.Context, domain.Mode) error           { return ErrNoSpace }
func (*Newcomer) SetAddressRules(context.Context, []netmap.Rule) error { return ErrNoSpace }
func (*Newcomer) HandInMap([]byte) (uint64, error)                     { return 0, ErrNoSpace }

func (*Newcomer) WatchServers(context.Context, []netmap.NodeID, func(netmap.NodeID, blobs.ServerNews) error) error {
	return ErrNoSpace
}

// A node is in its space.

func (n *Node) Join(JoinRequest) (JoinProgress, error) { return JoinProgress{}, n.StopJoin() }

func (n *Node) JoinProgress() (JoinProgress, <-chan struct{}, error) {
	if n.closedOff() {
		return JoinProgress{}, nil, domain.ErrClosedOff
	}
	return JoinProgress{State: JoinJoined}, nil, nil
}

func (n *Node) StopJoin() error {
	if n.closedOff() {
		return domain.ErrClosedOff
	}
	return ErrAlreadyInSpace
}
