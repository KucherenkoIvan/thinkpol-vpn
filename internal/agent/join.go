package agent

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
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
	"slices"
	"sync"
	"time"

	"github.com/KucherenkoIvan/go-kernel/app"
	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/tun"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
)

// JoinFile, in the data directory, is the link a machine joins by, with the keys
// it made for that. It is there from a Join until the space's first map is saved,
// or until StopJoin.
const JoinFile = "join.json"

const joinFileLimit = 8 << 10

var (
	// ErrJoined ends a Newcomer's adapter: the machine is in a space now.
	ErrJoined         = errors.New("agent: joined a space")
	ErrNoSpace        = errors.New("agent: this machine is in no space")
	ErrAlreadyInSpace = errors.New("agent: this machine is in a space")
	ErrNotJoining     = errors.New("agent: not joining a space")
	ErrBadJoinName    = errors.New("agent: not a name for a machine")
	// ErrConfigDiffers: config.json lacks the link's transport.
	ErrConfigDiffers = errors.New("agent: config.json doesn't fit the join")
)

const (
	// refusedInARow is how many times in a row the server has to answer as
	// somebody else before the link counts as dead.
	refusedInARow = 3
	// afterEnd is how long past the link's end a machine that was off may still
	// find that it was approved: the link's secret works for this long after an
	// approval. One that was waiting all along would have heard of it, but for
	// a connection lost just then (waitingAfterEnd).
	afterEnd        = 7 * 24 * time.Hour
	waitingAfterEnd = 10 * time.Minute
	// firstMapWait is for one approval; then the server is asked again, whose
	// answer may be another by now.
	firstMapWait = 2 * time.Minute
	joinRetryMin = 2 * time.Second
	joinRetryMax = time.Minute
)

type JoinRequest struct {
	Link string
	// Name empty is the host's.
	Name        string
	LAN, Tunnel bool
	// KillSwitch is ignored without Tunnel.
	KillSwitch bool
}

type JoinState uint8

const (
	JoinConnecting JoinState = iota + 1
	JoinWaiting
	JoinApproved
	// The rest are final.
	JoinJoined
	JoinUsed
	JoinDeclined
	// JoinEnded: or this machine's clock is wrong, which looks the same.
	JoinEnded
)

func (s JoinState) String() string {
	switch s {
	case JoinConnecting:
		return "connecting"
	case JoinWaiting:
		return "waiting"
	case JoinApproved:
		return "approved"
	case JoinJoined:
		return "joined"
	case JoinUsed:
		return "used"
	case JoinDeclined:
		return "declined"
	case JoinEnded:
		return "ended"
	}
	return "unknown"
}

func (s JoinState) Final() bool { return s >= JoinJoined }

type JoinProgress struct {
	State JoinState
	// JoinCode is empty until the server keeps the join request.
	JoinCode string
	Until    time.Time
}

// joinFile is JoinFile's content.
type joinFile struct {
	Link         string `json:"link"`
	Name         string `json:"name,omitempty"`
	LAN          bool   `json:"lan"`
	Tunnel       bool   `json:"tunnel"`
	KillSwitch   bool   `json:"kill_switch"`
	MapKey       string `json:"map_private_key"`
	WireGuardKey string `json:"wireguard_private_key"`
	// Kept: the server had the join request once, so it may have been approved
	// since, however the link looks now.
	Kept bool `json:"kept"`
}

type joining struct {
	file     joinFile
	link     join.Link
	keys     NodeKeys // without an ID
	progress JoinProgress
}

func (f joinFile) open() (*joining, error) {
	j := &joining{file: f}
	var err error
	if j.link, err = join.ParseLink(f.Link); err != nil {
		return nil, err
	}
	var errMap, errWireGuard error
	j.keys.Map, errMap = netmap.ParseNodePrivateKey(f.MapKey)
	j.keys.WireGuard, errWireGuard = netmap.ParseWireGuardPrivateKey(f.WireGuardKey)
	if errMap != nil || errWireGuard != nil {
		return nil, errors.New("its keys don't read") // never the values
	}
	j.progress = JoinProgress{State: JoinConnecting, Until: j.link.Until}
	return j, nil
}

// outsideSpace goes by the files. Without a map a JoinFile means that the joining
// isn't over, whatever it has saved already. With -no-config, or no local API to
// get a link by, the node must have its space.
func (c Config) outsideSpace() bool {
	if c.DataDir == "" || c.NoConfig || c.APISocket == "" {
		return false
	}
	missing := func(path string) bool {
		_, err := os.Lstat(path)
		return errors.Is(err, fs.ErrNotExist)
	}
	if !missing(c.MapPath()) {
		return false
	}
	return !missing(filepath.Join(c.DataDir, JoinFile)) ||
		missing(filepath.Join(c.spaceDir(), NodeKeyFile)) && missing(filepath.Join(c.spaceDir(), TrustFile))
}

// OutsideSpace: cfg is a device's that is in no space yet, for a [Newcomer] to run.
func OutsideSpace(cfg Config) bool {
	return !cfg.ClosedOff() && cfg.outsideSpace()
}

// AwaitsMap: cfg's node has its keys and no map yet, as a machine set up over SSH until
// the admin first publishes it. Nothing of it listens or touches the host until then.
func AwaitsMap(cfg Config) bool {
	there := func(path string) bool { _, err := os.Lstat(path); return err == nil }
	_, err := os.Lstat(cfg.MapPath())
	return errors.Is(err, fs.ErrNotExist) && !OutsideSpace(cfg) &&
		there(filepath.Join(cfg.spaceDir(), NodeKeyFile)) && there(filepath.Join(cfg.spaceDir(), TrustFile))
}

// Newcomer runs a machine that is in no space (doc.go, "Joining a space").
type Newcomer struct {
	// none answers what a node without a data plane answers.
	none    *Node
	version string
	code    func(netmap.SpaceID, []byte, netmap.WireGuardKey, netmap.NodePublicKey) string

	mu      sync.Mutex
	joining *joining // nil: no link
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
		none:    &Node{cfg: cfg, logs: logs, plat: plat, report: report{isolation: cfg.Isolation, mode: cfg.Defaults.Mode}},
		version: version, code: join.Code, cancel: func() {}, changed: make(chan struct{}), stopped: make(chan struct{}),
	}
	n.none.report.killSwitch = KillSwitchStatus{Error: KillSwitchNotApplied}
	n.none.report.programsIdle(cfg.Programs)
	j, err := readJoinFile(cfg.DataDir)
	if err != nil {
		return nil, &ConfigError{fmt.Errorf("%s: %w; remove it, and join with a new join link", filepath.Join(cfg.DataDir, JoinFile), err)}
	}
	n.joining = j
	return n, nil
}

// readJoinFile returns nil without a file.
func readJoinFile(dir string) (*joining, error) {
	d, err := openTrustedDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	data, _, err := d.read(JoinFile, joinFileLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var f joinFile
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		err = dec.Decode(&f)
	}
	if err != nil {
		return nil, err
	}
	return f.open()
}

func (n *Newcomer) write(f joinFile) error {
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	d, err := makeTrustedDir(n.none.cfg.DataDir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.write(JoinFile, data)
}

func removeJoinFile(dir string) error { return removeTrusted(dir, JoinFile) }

func removeTrusted(dir, name string) error {
	d, err := openTrustedDir(dir)
	if err == nil {
		err = d.remove(name)
		_ = d.Close()
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Join returns at once; the work goes on, over restarts too, until a final state
// or StopJoin.
func (n *Newcomer) Join(r JoinRequest) (JoinProgress, error) {
	link, err := join.ParseLink(r.Link)
	if err != nil {
		return JoinProgress{}, err
	}
	if !r.LAN && !r.Tunnel {
		return JoinProgress{}, join.ErrNothingAsked
	}
	if r.Name != "" {
		if err := netmap.CheckLabel(r.Name); err != nil {
			return JoinProgress{}, fmt.Errorf("%w: %w", ErrBadJoinName, err)
		}
	}
	// A config.json that is there stays as its owner wrote it.
	if cfg := n.none.cfg; !cfg.builtin && !slices.Contains(cfg.Allowed.Transports, link.Server.Transport) {
		return JoinProgress{}, ErrConfigDiffers
	}
	text, err := link.Encode()
	if err != nil {
		return JoinProgress{}, err
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	mapKey, wireGuard := netmap.GenerateNodeKey(), netmap.GenerateWireGuardKey()
	f := joinFile{MapKey: hex.EncodeToString(mapKey[:]), WireGuardKey: hex.EncodeToString(wireGuard[:])}
	if j := n.joining; j != nil {
		same := j.file.Link == text
		switch {
		case j.progress.State == JoinJoined:
			return JoinProgress{}, ErrAlreadyInSpace
		case same && !j.progress.State.Final():
			return j.progress, nil
		case same: // tried again, as the machine the server may know
			f = j.file
		}
	}
	f.Link, f.Name, f.LAN, f.Tunnel, f.KillSwitch = text, r.Name, r.LAN, r.Tunnel, r.KillSwitch
	j, err := f.open()
	if err != nil {
		return JoinProgress{}, err
	}
	if err := n.write(f); err != nil {
		return JoinProgress{}, err
	}
	n.replaceLocked(j)
	return j.progress, nil
}

func (n *Newcomer) replaceLocked(j *joining) {
	n.cancel()
	n.joining = j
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
	return n.joining.progress, n.changed, nil
}

func (n *Newcomer) StopJoin() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.joining != nil && n.joining.progress.State == JoinJoined {
		return ErrAlreadyInSpace
	}
	cfg := n.none.cfg
	// Keys that a crash left without a map would keep the next start from running;
	// the link goes last, so that one more crash changes nothing.
	for _, name := range []string{NodeKeyFile, TrustFile} {
		if err := removeTrusted(cfg.spaceDir(), name); err != nil {
			return err
		}
	}
	if err := removeJoinFile(cfg.DataDir); err != nil {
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
		if j == nil || j.progress.State.Final() {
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
		state := n.pursue(work, j)
		cancel()
		if state == JoinJoined && ctx.Err() == nil {
			return ErrJoined
		}
	}
}

// pursue returns j's final state, or zero once ctx ends.
func (n *Newcomer) pursue(ctx context.Context, j *joining) JoinState {
	log := n.none.logs
	for wait := joinRetryMin; ; wait = min(2*wait, joinRetryMax) {
		state, err := n.attempt(ctx, j)
		if ctx.Err() != nil && state != JoinJoined {
			return 0
		}
		if err == nil {
			log.Info("joining a space is over", "state", state)
			n.show(j, func(p *JoinProgress) { p.State = state })
			return state
		}
		log.Warn("joining a space failed, trying again", "in", wait, "err", path.RedactError(err))
		if !pause(ctx, wait) {
			return 0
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

// show does nothing for a joining that was replaced meanwhile.
func (n *Newcomer) show(j *joining, change func(*JoinProgress)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.joining == j {
		change(&j.progress)
		n.changedLocked()
	}
}

func (n *Newcomer) attempt(ctx context.Context, j *joining) (JoinState, error) {
	cfg := n.none.cfg
	reg, err := n.none.plat.Transports(TransportOptions{RoutesAll: func() bool { return false }, Options: cfg.TransportOptions, Log: n.none.logs.Logger})
	if err != nil {
		return 0, err
	}
	forget, err := n.routeTo(ctx, j.link.Server)
	if err != nil {
		return 0, err
	}
	a, err := n.askServer(ctx, j, reg)
	forget() // firstMap has a route table of its own
	if err != nil {
		return 0, err
	}
	switch a.Outcome {
	case join.Approved:
	case join.Used:
		return JoinUsed, nil
	case join.Declined:
		return JoinDeclined, nil
	default:
		return JoinEnded, nil
	}
	n.show(j, func(p *JoinProgress) { p.State = JoinApproved })
	keys := j.keys
	keys.ID = a.Approval.Node
	m, err := n.firstMap(ctx, j.link, keys, *a.Approval, reg)
	if err != nil {
		return 0, fmt.Errorf("the first map: %w", err)
	}
	return JoinJoined, n.save(j, keys, m)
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

// askServer returns the answer that decides, or Ended where the link is dead and
// nobody says so.
func (n *Newcomer) askServer(ctx context.Context, j *joining, reg *transport.Registry) (join.Answer, error) {
	ended := join.Answer{Outcome: join.Ended}
	kept := j.file.Kept
	end := j.link.Until
	if kept {
		end = end.Add(afterEnd)
	}
	if !time.Now().Before(end) {
		return ended, nil
	}
	ask, err := j.ask(n.version)
	if err != nil {
		return ended, err
	}
	tr, ok := reg.Get(j.link.Server.Transport)
	if !ok {
		return ended, fmt.Errorf("no transport %s", j.link.Server.Transport)
	}
	dials := make(chan error, 16)
	if reg, err = transport.NewRegistry(watchedTransport{tr, dials}); err != nil {
		return ended, err
	}

	ctx, cancel := context.WithCancel(ctx)
	answers, stopped := make(chan join.Answer, 16), make(chan error, 1)
	go func() {
		opts := n.none.tuning.path
		opts.Log, opts.Links = n.none.logs.Logger, n.none.cfg.LinkOptions
		stopped <- dataplane.AskToJoin(ctx, reg, j.link, ask, opts, func(a join.Answer) {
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
	timer := time.NewTimer(time.Until(end))
	defer timer.Stop()
	for refused := 0; ; {
		select {
		case <-ctx.Done():
			return ended, ctx.Err()
		case err := <-stopped:
			running = false
			return ended, errors.Join(err, ctx.Err())
		case <-timer.C:
			n.setKept(j, false) // so a restart says so at once
			return ended, nil
		case err := <-dials:
			if !errors.Is(err, reality.ErrNotAuthenticated) {
				refused = 0
			} else if refused++; refused >= refusedInARow && (!kept || !time.Now().Before(j.link.Until)) {
				// Still kept: if the server was only starting, a restart, or the
				// link once more, may find an approval.
				return ended, nil
			}
		case a := <-answers:
			if a.Outcome != join.Kept {
				n.setKept(j, a.Outcome == join.Approved)
				return a, nil
			}
			timer.Reset(time.Until(j.link.Until.Add(waitingAfterEnd)))
			if !kept {
				kept = true
				n.setKept(j, true)
			}
			n.showWaiting(j)
		}
	}
}

func (j *joining) ask(version string) (join.Ask, error) {
	r := join.Request{
		WireGuardKey: j.keys.WireGuard.Public(), MapKey: j.keys.Map.Public(), Name: j.file.Name,
		System: runtime.GOOS + "/" + runtime.GOARCH, Version: version, LAN: j.file.LAN, Tunnel: j.file.Tunnel,
	}
	r.Host, _ = os.Hostname()
	sealed, err := r.Seal(j.link.Admin)
	if err != nil {
		return join.Ask{}, err
	}
	return join.Ask{Machine: join.MachineTag(r.WireGuardKey), Sealed: [join.SealedSize]byte(sealed)}, nil
}

func (n *Newcomer) setKept(j *joining, kept bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.joining != j || j.file.Kept == kept {
		return
	}
	j.file.Kept = kept
	if err := n.write(j.file); err != nil {
		n.none.logs.Error("joining a space: whether the server has the join request isn't recorded", "err", err)
	}
}

func (n *Newcomer) showWaiting(j *joining) {
	p, _, err := n.JoinProgress()
	if err != nil {
		return
	}
	code := p.JoinCode
	if code == "" {
		code = n.code(j.link.Space, j.link.Server.Credential, j.keys.WireGuard.Public(), j.keys.Map.Public())
	}
	n.show(j, func(p *JoinProgress) { p.State, p.JoinCode = JoinWaiting, code })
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
			return checkFirstMap(envelope, l, keys)
		}
		if !pause(ctx, joinRetryMin) {
			return nil, err
		}
	}
}

func checkFirstMap(envelope []byte, l join.Link, keys NodeKeys) (*netmap.Map, error) {
	m, err := netmap.Verify(envelope, netmap.Trust{SpaceID: l.Space, SigningKey: l.SigningKey})
	if err != nil {
		return nil, err
	}
	_, err = openSection(m, keys)
	return m, err
}

// save writes what makes the machine a node of its space, the map last: until it
// is there a restart goes on joining (outsideSpace), and from then on it is a node.
func (n *Newcomer) save(j *joining, keys NodeKeys, m *netmap.Map) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.joining != j || n.quit {
		return context.Canceled
	}
	cfg, log := n.none.cfg, n.none.logs
	if err := writeJoinedConfig(cfg.ConfigPath, j.file.Tunnel); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := savePreferences(cfg.DataDir, j.file); err != nil {
		return err
	}
	if keepsConnect(cfg) {
		if err := n.none.plat.ConnectRecord.Save(true); err != nil {
			log.Error("this machine joins its space disconnected: thinkpol connect connects it", "err", err)
		}
	}
	for _, f := range []struct {
		path string
		data []byte
	}{
		{filepath.Join(cfg.spaceDir(), NodeKeyFile), nodeKeyText(keys)},
		{filepath.Join(cfg.spaceDir(), TrustFile), trustText(m.Trust())},
		{cfg.MapPath(), m.Bytes()},
	} {
		if err := writeTrusted(f.path, f.data); err != nil {
			return err
		}
	}
	if err := removeJoinFile(cfg.DataDir); err != nil {
		log.Warn("the link this machine joined by is still on disk; the next start removes it", "err", err)
	}
	j.progress.State = JoinJoined
	n.changedLocked()
	return nil
}

// savePreferences leaves the member's other choices as they are.
func savePreferences(dir string, f joinFile) error {
	d, err := makeTrustedDir(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	p, err := readPreferences(d)
	if err != nil {
		return err
	}
	p.Mode = preferencesv1.RouteScope_ROUTE_SCOPE_LAN.Enum()
	if f.Tunnel {
		p.Mode, p.KillSwitch = preferencesv1.RouteScope_ROUTE_SCOPE_TUNNEL.Enum(), &f.KillSwitch
	}
	data, err := proto.Marshal(p)
	if err != nil {
		return err
	}
	return d.write(PreferencesFile, data)
}

func writeTrusted(path string, data []byte) error {
	d, err := makeTrustedDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.write(filepath.Base(path), data)
}

func writeJoinedConfig(path string, tunnel bool) error {
	fs := flag.NewFlagSet("", flag.ContinueOnError)
	init := BindInitFlags(fs)
	mode := "lan"
	if tunnel {
		mode = "tunnel"
	}
	if err := fs.Set("mode", mode); err != nil {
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
