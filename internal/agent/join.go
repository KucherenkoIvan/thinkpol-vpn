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
	"sync"
	"time"

	"github.com/KucherenkoIvan/go-kernel/app"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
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
	ErrJoined     = errors.New("agent: joined a space")
	ErrNoSpace    = errors.New("agent: this machine is in no space")
	ErrNotJoining = errors.New("agent: not joining a space")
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
	// none answers what a node without a data plane answers.
	none    *Node
	version string
	code    func(netmap.SpaceID, []byte, netmap.WireGuardKey, netmap.NodePublicKey) string

	mu      sync.Mutex
	joining *domain.Joining // nil: no link
	// first are the keys made for the space that begins here; nil: none are.
	first *NodeKeys
	// cancel stops the work on joining.
	cancel  context.CancelFunc
	changed chan struct{} // closed at the next change of joining, or at a Quit
	quit    bool
	stopped chan struct{} // closed once the adapter returned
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
	n := &Newcomer{
		none:    &Node{cfg: cfg, logs: logs, plat: plat, report: report{isolation: cfg.Isolation, mode: routetable.Mode(domain.Settle(domain.Choices{}, cfg.Defaults).Mode)}},
		version: version, code: join.Code, cancel: func() {}, changed: make(chan struct{}), stopped: make(chan struct{}),
	}
	n.none.report.killSwitch = KillSwitchStatus{Error: KillSwitchNotApplied}
	n.none.report.programsIdle(cfg.Programs)
	r, err := cfg.folder().JoinRecord()
	if err == nil && r.Link == "" {
		n.first = &NodeKeys{ID: r.Node, Map: r.Map, WireGuard: r.WireGuard}
	} else if err == nil {
		n.joining, err = domain.ResumeJoining(*r)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, &ConfigError{Err: fmt.Errorf("%s: %w; remove it, and join with a new join link", filepath.Join(cfg.DataDir, folder.JoinFile), err)}
	}
	return n, nil
}

// Join returns at once; the work goes on, over restarts too, until a final state
// or StopJoin.
func (n *Newcomer) Join(r JoinRequest) (JoinProgress, error) {
	transports := n.transports()
	fresh := domain.JoinKeys{Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}

	n.mu.Lock()
	defer n.mu.Unlock()
	j, err := n.joining.Join(r, transports, fresh)
	if err != nil {
		return JoinProgress{}, err
	}
	if j != n.joining {
		if err := n.none.cfg.folder().SaveJoinRecord(j.Record()); err != nil {
			return JoinProgress{}, err
		}
		n.replaceLocked(j)
	}
	return j.Progress(), nil
}

// transports are config.json's, which stays as its owner wrote it; nil: there is none.
func (n *Newcomer) transports() []string {
	if n.none.cfg.builtin {
		return nil
	}
	return append([]string{}, n.none.cfg.Allowed.Transports...)
}

// replaceLocked is for when the join record is another.
func (n *Newcomer) replaceLocked(j *domain.Joining) {
	n.cancel()
	n.joining, n.first = j, nil
	n.changedLocked()
}

func (n *Newcomer) changedLocked() {
	close(n.changed)
	n.changed = make(chan struct{})
}

// JoinProgress's channel is closed once it has changed.
func (n *Newcomer) JoinProgress() (JoinProgress, <-chan struct{}, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.joining == nil {
		return JoinProgress{}, nil, ErrNotJoining
	}
	return n.joining.Progress(), n.changed, nil
}

func (n *Newcomer) StopJoin() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case n.joining == nil:
		return nil
	case n.joining.Progress().State == JoinJoined:
		return ErrAlreadyInSpace
	}
	if err := n.none.cfg.folder().StopJoin(); err != nil {
		return err
	}
	n.replaceLocked(nil)
	return nil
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
	defer close(n.stopped)
	n.none.logs.Info("this machine is in no space: `thinkpol join <join link>` joins one")
	for {
		n.mu.Lock()
		if n.quit {
			n.mu.Unlock()
			return ErrQuit
		}
		if ctx.Err() != nil { // even if it has just joined: the next start is a node's
			n.mu.Unlock()
			return nil
		}
		j, changed := n.joining, n.changed
		if j != nil && j.Progress().State == JoinJoined {
			n.mu.Unlock()
			return ErrJoined
		}
		if j == nil || j.Progress().State.Final() {
			n.mu.Unlock()
			select {
			case <-ctx.Done():
			case <-changed:
			}
			continue
		}
		work, cancel := context.WithCancel(ctx)
		n.cancel = cancel
		n.mu.Unlock()
		n.pursue(work, j)
		cancel()
	}
}

// pursue returns once j is over, or ctx ends.
func (n *Newcomer) pursue(ctx context.Context, j *domain.Joining) {
	log := n.none.logs
	for {
		err := n.attempt(ctx, j)
		if state := j.Progress().State; state.Final() {
			log.Info("joining a space is over", "state", state)
			return
		}
		if ctx.Err() != nil {
			return
		}
		wait := j.Failed()
		log.Warn("joining a space failed, trying again", "in", wait, "err", path.RedactError(err))
		if !pause(ctx, wait) {
			return
		}
	}
}

// pause is false once ctx ends.
func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d/2 + rand.N(d)): //nolint:gosec // spread, not a secret
		return true
	}
}

// move has j take what happened, then records and shows what became of it. Only the
// goroutine that pursues j moves it, and not once it was replaced.
func (n *Newcomer) move(j *domain.Joining, happened func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.joining != j {
		return
	}
	kept, shown := j.Record().Kept, j.Progress()
	happened()
	if r := j.Record(); r.Kept != kept {
		if err := n.none.cfg.folder().SaveJoinRecord(r); err != nil {
			n.none.logs.Error("joining a space: whether the server has the join request isn't recorded", "err", err)
		}
	}
	if j.Progress() != shown {
		n.changedLocked()
	}
}

// attempt's error is why j isn't over yet.
func (n *Newcomer) attempt(ctx context.Context, j *domain.Joining) error {
	cfg := n.none.cfg
	reg, err := n.none.plat.Transports(TransportOptions{RoutesAll: func() bool { return false }, Options: cfg.TransportOptions, Log: n.none.logs.Logger})
	if err != nil {
		return err
	}
	forget, err := n.routeTo(ctx, j.Link().Server)
	if err != nil {
		return err
	}
	approval, err := n.askServer(ctx, j, reg)
	forget() // firstMap has a route table of its own
	if err != nil || approval == nil {
		return err
	}
	keys := NodeKeys{ID: approval.Node, Map: j.Record().Map, WireGuard: j.Record().WireGuard}
	m, err := n.firstMap(ctx, j.Link(), keys, *approval, reg)
	if err != nil {
		return fmt.Errorf("the first map: %w", err)
	}
	return n.save(j, keys, m)
}

// routeTo gives a Mac's link to the server the route it needs beside another VPN
// (routetable's doc.go, "The links' sockets").
func (n *Newcomer) routeTo(ctx context.Context, server netmap.Endpoint) (forget func(), err error) {
	if runtime.GOOS != "darwin" || !server.Address.IsValid() {
		return func() {}, nil
	}
	rt, err := n.none.plat.NewRouteTable(n.none.logs.Logger, nil)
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

// askServer returns the server's approval, or nil once j is over without one.
func (n *Newcomer) askServer(ctx context.Context, j *domain.Joining, reg *transport.Registry) (*join.Approval, error) {
	n.move(j, func() { j.Ask(time.Now()) })
	if j.Progress().State.Final() {
		return nil, nil
	}
	ask, err := askOf(j, n.version)
	if err != nil {
		return nil, err
	}
	link := j.Link()
	tr, ok := reg.Get(link.Server.Transport)
	if !ok {
		return nil, fmt.Errorf("no transport %s", link.Server.Transport)
	}
	dials := make(chan error, 16)
	if reg, err = transport.NewRegistry(watchedTransport{tr, dials}); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	answers, stopped := make(chan join.Answer, 16), make(chan error, 1)
	go func() {
		opts := n.none.tuning.path
		opts.Log, opts.Links = n.none.logs.Logger, n.none.cfg.LinkOptions
		stopped <- dataplane.AskToJoin(ctx, reg, link, ask, opts, func(a join.Answer) {
			select {
			case answers <- a:
			case <-ctx.Done():
			}
		})
	}()
	// Its connections are closed before the tunnel opens one with the same secret.
	running := true
	defer func() {
		cancel()
		if running {
			<-stopped
		}
	}()
	timer := time.NewTimer(time.Until(j.Deadline()))
	defer timer.Stop()
	for !j.Progress().State.Final() {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case err := <-stopped:
			running = false
			return nil, errors.Join(err, ctx.Err())
		case <-timer.C:
			n.move(j, j.Passed)
		case err := <-dials:
			n.move(j, func() { j.Dialed(errors.Is(err, transport.ErrRefused), time.Now()) })
		case a := <-answers:
			n.move(j, func() { j.Answered(a.Outcome) })
			switch a.Outcome {
			case join.Approved:
				return a.Approval, nil
			case join.Kept:
				timer.Reset(time.Until(j.Deadline()))
				code := j.Progress().JoinCode
				if code == "" {
					code = n.code(link.Space, link.Server.Credential, j.Record().WireGuard.Public(), j.Record().Map.Public())
				}
				n.move(j, func() { j.Wait(code) })
			}
		}
	}
	return nil, nil
}

func askOf(j *domain.Joining, version string) (join.Ask, error) {
	machine := j.Record()
	r := join.Request{
		WireGuardKey: machine.WireGuard.Public(), MapKey: machine.Map.Public(), Name: machine.Name,
		System: runtime.GOOS + "/" + runtime.GOARCH, Version: version, LAN: machine.LAN, Tunnel: machine.Tunnel,
	}
	r.Host, _ = os.Hostname()
	sealed, err := r.Seal(j.Link().Admin)
	if err != nil {
		return join.Ask{}, err
	}
	return join.Ask{Machine: join.MachineTag(r.WireGuardKey), Sealed: [join.SealedSize]byte(sealed)}, nil
}

// watchedTransport tells how each dial went.
type watchedTransport struct {
	transport.Transport
	dials chan<- error
}

func (t watchedTransport) Dialer() transport.Dialer {
	return watchedDialer{t.Transport.Dialer(), t.dials}
}

type watchedDialer struct {
	transport.Dialer
	dials chan<- error
}

func (d watchedDialer) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	l, err := d.Dialer.Dial(ctx, endpoint, cfg)
	select {
	case d.dials <- err:
	default:
	}
	return l, err
}

// firstMap opens a tunnel to the link's server and to nothing else, and fetches
// the map through it. The server isn't trusted with it: the link's key signed the
// map, or it isn't taken.
func (n *Newcomer) firstMap(ctx context.Context, l join.Link, keys NodeKeys, a join.Approval, reg *transport.Registry) (*netmap.Map, error) {
	ctx, cancel := context.WithTimeout(ctx, firstMapWait)
	defer cancel()
	none := n.none
	r := &runner{dp: DataPlane{
		Keys: keys, Registry: reg, Interface: none.cfg.Interface, LinkOptions: none.cfg.LinkOptions, Log: none.logs.Logger,
		RouteTable: true, Mode: routetable.ModeLAN, Namespace: none.plat.WorkerHost, Device: &none.plat.DeviceHost,
		tuning: none.tuning,
	}}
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
		if !pause(ctx, firstMapRetry) {
			return nil, err
		}
	}
}

// save writes what makes the machine a node of its space, the map last: until it
// is there a restart goes on joining (outsideSpace), and from then on it is a node.
func (n *Newcomer) save(j *domain.Joining, keys NodeKeys, m *netmap.Map) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.joining != j || n.quit {
		return context.Canceled
	}
	if err := n.becomeNode(j.Record().JoinRequest, keys, m); err != nil {
		return err
	}
	j.Joined()
	n.changedLocked()
	return nil
}

func (n *Newcomer) becomeNode(r JoinRequest, keys NodeKeys, m *netmap.Map) error {
	cfg, log := n.none.cfg, n.none.logs
	if err := writeJoinedConfig(cfg.ConfigPath, r.Tunnel); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	choices, err := cfg.folder().Choices()
	if err != nil {
		return err
	}
	if err := choices.Change(r.Choices()); err != nil {
		return err
	}
	if keepsConnect(cfg) {
		if err := n.none.plat.ConnectRecord.Save(true); err != nil {
			log.Error("this machine joins its space disconnected: thinkpol connect connects it", "err", err)
		}
	}
	if err := cfg.folder().Save(folder.Space{Keys: keys, Trust: m.Trust(), Map: m.Bytes()}); err != nil {
		return err
	}
	if err := cfg.folder().RemoveJoinRecord(); err != nil {
		log.Warn("what this machine joined by is still on disk; the next start removes it", "err", err)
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
func (*Newcomer) SetMode(context.Context, routetable.Mode) error       { return ErrNoSpace }
func (*Newcomer) SetAddressRules(context.Context, []netmap.Rule) error { return ErrNoSpace }
func (*Newcomer) HandInMap([]byte) (uint64, error)                     { return 0, ErrNoSpace }

func (*Newcomer) WatchServers(context.Context, []netmap.NodeID, func(netmap.NodeID, blobs.ServerNews) error) error {
	return ErrNoSpace
}

// A node is in its space.

func (n *Node) Join(JoinRequest) (JoinProgress, error) { return JoinProgress{}, n.StopJoin() }

func (n *Node) JoinProgress() (JoinProgress, <-chan struct{}, error) {
	if n.closedOff() {
		return JoinProgress{}, nil, ErrClosedOff
	}
	return JoinProgress{State: JoinJoined}, nil, nil
}

func (n *Node) StopJoin() error {
	if n.closedOff() {
		return ErrClosedOff
	}
	return ErrAlreadyInSpace
}
