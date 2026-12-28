package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/KucherenkoIvan/go-kernel/app"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/crashtrace"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/engine"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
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
	// Joins has the machine join or begin another space, and Spaces switches between those it
	// is in.
	Joins  *usecases.JoinCommands
	Spaces *usecases.SpaceCommands

	common
	state State
	// watcher and a device's blobs and p2p are set by Adapters (openMaps).
	watcher *mapWatcher
	blobs   *blobs.Service
	p2p     *engine.P2P
	// firstOfBoot: this boot has no record yet, so the start records its choice, and a
	// restart in this boot follows it whatever the configuration says by then.
	firstOfBoot bool

	turns  turns
	tuning tuning
}

// common is what a Node and a Newcomer have alike.
type common struct {
	cfg    Config
	logs   Logs
	plat   Platform
	report report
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
	n := &Node{common: common{cfg: cfg, logs: logs, plat: plat}, state: st, turns: newTurns()}
	n.DeviceCommands = &usecases.DeviceCommands{
		MapCommands: usecases.MapCommands{Member: member, Conn: domain.NewConnection(cfg.ClosedOff(), member.Out()),
			SettingsQuery: usecases.SettingsQuery{Choices: st.choices, Defaults: cfg.Defaults, FailClosed: cfg.FailClosedAfterCrash, LinksMarked: plat.LinksMarked, SuspendIdleLinks: plat.SuspendIdleLinks, PicksApps: plat.PicksApps}, Report: &n.report, Log: n.spaceLog()},
		Turns: n.turns, // the rest is runDevice's
	}
	if keepsConnect(cfg) {
		n.Record = plat.ConnectRecord
	}
	n.Spaces = &usecases.SpaceCommands{Member: member, Active: domain.Space{ID: st.Trust.SpaceID, Node: st.Keys.ID, Active: true}, GoOnIn: n.GoOnIn, LeaveActive: n.Leave}
	n.Joins = &usecases.JoinCommands{Member: member, In: n.Spaces.All, Joins: joinFiles{cfg.folder(), &n.common}, Log: logs.Logger}
	if own := folder.In(cfg.DataDir); cfg.waitsOutsideSpace() && cfg.folder() == own {
		n.Space = own
		if !cfg.ClosedOff() {
			n.Spaces.Files, n.Joins.Leave = spaceFiles{cfg}, n.GoOnIn
			n.Spaces.Resume(cfg.otherSpaces(logs.Logger))
		}
	}
	n.report = report{isolation: cfg.Isolation, space: st.Trust.SpaceID, spaces: n.Spaces.Others}
	if !cfg.ClosedOff() {
		n.report.killSwitch.Error = domain.KillSwitchNotApplied
	}
	n.TakeDefaults()
	n.report.show(n.Member, n.Conn)
	n.report.conn = domain.ConnectionStopped // nothing runs yet
	n.report.Took(n.Settings())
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
	} else if _, err := LoadState(cfg); AwaitsMap(cfg) && errors.Is(err, fs.ErrNotExist) {
		note = strings.TrimPrefix(note+"\nno map yet: it waits for the first one", "\n")
	} else if err != nil {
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

func (n *common) Status() Status { return n.report.status() }

// ErrLeft ends a node's adapter: the machine is in no space now.
var ErrLeft = errors.New("agent: left the space")

// ErrQuit ends a node's or a Newcomer's adapter: the member quit, and the service
// stays down.
var ErrQuit = errors.New("agent: the member quit")

func (n *common) closedOff() bool { return n.cfg.ClosedOff() }

// KeepLastRun keeps and logs what TakeCrashTrace found. Call it before the node
// runs; a file it can't empty fails the start, stderr detached.
func (n *common) KeepLastRun(ct *CrashTrace) error {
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
	if n.closedOff() && crashtrace.Exists(filepath.Join(n.cfg.DataDir, CrashTraceFile)) {
		n.logs.Warn("the data directory holds a crash trace, which a server keeps none of; it is not used (thinkpol service install removes it)", "entry", CrashTraceFile)
	}
	return ct.Release()
}

// routesAll is whether the TUN takes everything, and not the other nodes' addresses alone.
func (n *Node) routesAll() bool {
	return n.closedOff() || n.Settings().Mode != domain.ModeLAN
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
	n.resumeJoins()
	n.restore()
	n.openMaps(reload)
	reg, err := n.plat.Transports(TransportOptions{
		RoutesAll: n.routesAll, Options: n.cfg.TransportOptions, P2P: n.p2p.Transport(), Log: n.logs.Logger,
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

// resumeJoins goes on with the keys made to begin another space with. A link is done with: the
// machine joined by it, or a crash came before it had left this space, and the link is opened
// again. So are the keys of a space that the machine is in by now.
func (n *Node) resumeJoins() {
	r, err := n.cfg.folder().JoinRecord()
	if err != nil || r.Link != "" || slices.ContainsFunc(n.Spaces.All(), func(s domain.Space) bool { return s.Node == r.Node }) {
		r = nil
		if err := n.cfg.folder().RemoveJoinRecord(); err != nil {
			n.logs.Warn("what this machine joined by is still on disk", "err", err)
		}
	}
	_ = n.Joins.Resume(r) // fails for a link alone
}

// Ended comes once every adapter returned, err the first one's error, as they write to the
// space's files until then. For a member's switch to another space it puts that one's in
// place; what it returns ends the service or has it go on from the files.
func (n *Node) Ended(ctx context.Context, err error) error {
	var next netmap.SpaceID
	if to := n.Conn.Next(); to != nil {
		next = *to
	}
	return n.switched(ctx, err, next, n.Joins.Begin)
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
		n.openLinks()
	}
}

func (n *Node) p2pMemory() p2p.Memory {
	return folder.LinkMemory{Folder: n.cfg.folder(), Space: n.state.Trust.SpaceID, Log: n.logs.Logger}
}

func (n *Node) spaceLog() *slog.Logger { return n.logs.With("space", n.state.Trust.SpaceID.String()) }

func (n *Node) run(ctx context.Context, reg *transport.Registry, maps chan []byte) error {
	defer close(n.turns.stopped)
	defer func() { n.Conn.End(); n.showConnection() }()
	h := n.Member.Map().Header()
	n.logs.Info("starting", "isolation", cmp.Or(string(n.cfg.Isolation), "none"), "space", h.SpaceID, "node", n.state.Keys.ID, "version", h.Version, "map", n.cfg.MapPath())
	if n.firstOfBoot {
		n.RecordTaken()
	}
	if !n.routesAll() {
		n.logs.Info("mode lan: the route table takes the other nodes' overlay addresses alone, and everything else but the links follows the system's routing (another VPN's too); the space's rules, chains and the split tunnel don't apply, names outside the space resolve direct, the kill switch isn't applied, and there is no IPv6 leak guard",
			"kill_switch", n.Settings().KillSwitch)
	}
	if n.closedOff() {
		return n.runServer(ctx, reg, maps)
	}
	return n.runDevice(ctx, reg, maps)
}

func logOutput(l Logs) io.Writer {
	if l.out == nil {
		return io.Discard
	}
	return l.out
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
	case errors.Is(err, domain.ErrMapNotNewer):
	case err != nil:
		n.logs.Error("a newer map from a peer wasn't saved: this node keeps its map", "err", err)
	}
	return nil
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
