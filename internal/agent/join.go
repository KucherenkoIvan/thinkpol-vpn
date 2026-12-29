package agent

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"

	"github.com/KucherenkoIvan/go-kernel/app"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/engine"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// ErrRestart ends a node's or a Newcomer's adapter for the service to go on from the files, as
// at any start: joining, leaving or a switch changed the space, or the kill switch was set in
// none.
var ErrRestart = errors.New("agent: goes on from the files")

// waitsOutsideSpace: with -no-config, or no local API to get a link by, the node must have
// its space.
func (c Config) waitsOutsideSpace() bool {
	return c.DataDir != "" && !c.NoConfig && c.APISocket != ""
}

// outsideSpace goes by the files.
func (c Config) outsideSpace() bool { return c.waitsOutsideSpace() && c.folder().OutsideSpace() }

// OutsideSpace: cfg is a device's that is in no space yet, for a [Newcomer] to run.
func OutsideSpace(cfg Config) bool {
	return !cfg.ClosedOff() && cfg.outsideSpace()
}

// PutInPlace is a start's first step, before OutsideSpace says what to run.
func PutInPlace(cfg Config, log *slog.Logger) error {
	if cfg.ClosedOff() {
		return nil
	}
	cfg.DataDir = filepath.Clean(cfg.DataDir)
	if cfg.changesSpace() {
		if err := cfg.folder().PutInPlace(); err != nil {
			log.Error("putting another space in place failed: the service goes on in the one that is there", "err", err)
		}
	}
	return cfg.folder().SeparateChoices()
}

// changesSpace: the service goes on after its space is left or changed.
func (c Config) changesSpace() bool {
	return c.waitsOutsideSpace() && c.folder() == folder.In(c.DataDir)
}

// AwaitsMap: cfg's node has its keys and no map yet, as a machine set up over SSH until
// the admin first publishes it. Nothing of it listens or touches the host until then.
func AwaitsMap(cfg Config) bool { return !OutsideSpace(cfg) && cfg.folder().AwaitsMap() }

// Newcomer runs a machine that is in no space (doc.go, "Joining a space").
type Newcomer struct {
	common
	*usecases.JoinCommands
	Spaces *usecases.SpaceCommands
	server *engine.JoinServer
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
	if err := cfg.folder().Forget(cfg.blobDir()); err != nil {
		return nil, fmt.Errorf("the space that this machine left isn't all removed: %w", err)
	}
	n := &Newcomer{common: common{cfg: cfg, logs: logs, plat: plat, report: report{isolation: cfg.Isolation, mode: domain.Settle(domain.Choices{}, cfg.Defaults, domain.Choices{}).Mode,
		killSwitch: domain.KillSwitchStatus{Error: domain.KillSwitchNotApplied}}}}
	choices, err := cfg.folder().Choices()
	if err != nil {
		return nil, err
	}
	n.Spaces = &usecases.SpaceCommands{Files: spaceFiles{cfg.folder(), cfg, logs.Logger}, LeaveActive: func(context.Context) error { return domain.ErrNoSpace }}
	n.Spaces.Resume(cfg.otherSpaces(logs.Logger))
	n.report.spaces = n.Spaces.Others
	settings := &usecases.SettingsQuery{Choices: choices, Defaults: cfg.Defaults, LinksMarked: plat.LinksMarked}
	n.report.connectOnBoot = settings.Settings().ConnectOnBoot
	network := host.NewNetwork(host.NetworkOptions{Namespace: plat.Namespace, Device: &n.plat.Device, Log: logs.Logger,
		Followed: func() { _ = n.FollowKillSwitch() }}) // how it went is logged, and in the status
	n.server = joinServer(cfg, logs.Logger, &n.plat, version, network, func() bool { return settings.KillSwitchInNoSpace().AllowsRouter() })
	n.JoinCommands = &usecases.JoinCommands{Spaces: n.Spaces, Joins: joinFiles{cfg.folder(), &n.common, n.server.Ways}, Server: n.server, Log: logs.Logger,
		KillSwitch: host.NewKillSwitch(&n.plat.Device, network, logs.Logger), Settings: settings, Subnets: plat.Subnets, Report: &n.report}
	n.Spaces.Restart = n.Restart
	n.report.joining = func() bool {
		p, _, err := n.JoinProgress()
		return err == nil && !p.State.Final()
	}
	n.report.programsIdle(cfg.Programs)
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
// returns ErrRestart once a [Node] can take over from the files, or another Newcomer.
func (n *Newcomer) Adapters() ([]app.Adapter, error) {
	if err := Supported(false); err != nil {
		return nil, err
	}
	unlock, err := n.plat.LockHost()
	if err != nil {
		return nil, err
	}
	return []app.Adapter{{Name: "newcomer", Run: func(ctx context.Context) error {
		defer unlock()
		return n.run(ctx)
	}}}, nil
}

func (n *Newcomer) run(ctx context.Context) error {
	n.logs.Info("this machine is in no space: `thinkpol join <join link>` joins one")
	_ = n.FollowKillSwitch()
	if err := n.plat.PassUsers(nil, nil); err != nil {
		n.logs.Warn("removing the way around the kill switch of a node that crashed failed", "err", err)
	}
	switch restarts, quit := n.Run(ctx); {
	case quit:
		return ErrQuit
	case restarts:
		return ErrRestart
	}
	return nil
}

type spaceFiles struct {
	folder.Folder
	cfg Config
	log *slog.Logger
}

// Activate refuses what a start would, while there is still one that runs.
func (f spaceFiles) Activate(id netmap.SpaceID) error {
	if _, err := f.cfg.loadOther(id); err != nil {
		f.log.Warn("a space of this machine can't be read: it can only be left", "space", id, "err", err)
		return domain.ErrSpaceUnreadable
	}
	return f.Folder.Activate(id)
}

func (f spaceFiles) LeaveOther(id netmap.SpaceID) error {
	return f.Folder.LeaveOther(id, f.cfg.blobDir())
}

type joinFiles struct {
	folder.Folder
	of *common
	// ways are the joining's, which the node goes on with; a node has none.
	ways *engine.Ways
}

func (f joinFiles) Transports() []string {
	if f.of.cfg.builtin {
		return nil
	}
	return append([]string{}, f.of.cfg.Allowed.Transports...) // a config.json that is there stays as its owner wrote it
}

func (f joinFiles) Stopped() *domain.JoinRecord {
	r, _ := f.StoppedJoin() // one that doesn't read is as good as none
	return r
}

func (f joinFiles) Save(j *domain.Joining) error { return f.SaveJoinRecord(j.Record()) }

func (f joinFiles) MakeNode(j *domain.Joining, node netmap.NodeID, m *netmap.Map) error {
	cfg, log, r := f.of.cfg, f.of.logs, j.Record()
	section, err := domain.OpenSection(m, r.Map, node)
	if err != nil {
		return err
	}
	tunnel := section.Node.Tunnel
	if err := writeJoinedConfig(cfg.ConfigPath, r.Mode(tunnel)); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	in := f.Folder
	if !f.OutsideSpace() {
		in = f.Other(m.Trust().SpaceID)
	}
	choices, err := in.Choices()
	if err != nil {
		return err
	}
	if err := choices.Change(r.Choices(choices.Get(), tunnel)); err != nil {
		return err
	}
	if keepsConnect(cfg) {
		if err := f.of.plat.ConnectRecord.Save(true); err != nil {
			log.Error("this machine joins its space disconnected: thinkpol connect connects it", "err", err)
		}
	}
	if err := in.Save(folder.Space{Keys: NodeKeys{ID: node, Map: r.Map, WireGuard: r.WireGuard}, Trust: m.Trust(), Map: m.Bytes()}); err != nil {
		return err
	}
	if r.Link != "" {
		if b := f.ways.Load(); b != nil {
			folder.LinkMemory{Folder: in, Space: m.Trust().SpaceID, Log: log.Logger}.Save(b)
		}
	}
	if err := f.RemoveJoinRecord(); err != nil {
		log.Warn("what this machine joined by is still on disk; the next start removes it", "err", err)
	}
	return nil
}

func writeJoinedConfig(path string, mode domain.Mode) error {
	fs := flag.NewFlagSet("", flag.ContinueOnError)
	init := BindInitFlags(fs)
	if err := fs.Set("mode", string(mode)); err != nil {
		return err
	}
	return InitConfig(path, init)
}

func (n *Newcomer) HandInMap(envelope []byte) (uint64, error) {
	if n.Spaces.Others().Find(netmap.SpaceOf(envelope)) != nil {
		return 0, domain.ErrSpaceNotActive
	}
	return 0, domain.ErrNoSpace
}

func (*Newcomer) WatchServers(context.Context, []netmap.NodeID, bool, func(netmap.NodeID, blobs.ServerNews) error) error {
	return domain.ErrNoSpace
}
