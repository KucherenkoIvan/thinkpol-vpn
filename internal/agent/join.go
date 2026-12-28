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

// ErrJoined ends a Newcomer's adapter: the machine is in a space now.
var ErrJoined = errors.New("agent: joined a space")

// ErrSwitched ends a Node's or a Newcomer's adapter for the service to go on in another space
// or in none, from the files once Ended put them in place.
var ErrSwitched = errors.New("agent: switched the space")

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
	n.Spaces = &usecases.SpaceCommands{Files: spaceFiles{cfg}, LeaveActive: func(context.Context) error { return domain.ErrNoSpace }}
	n.Spaces.Resume(cfg.otherSpaces(logs.Logger))
	n.report.spaces = n.Spaces.Others
	settings := &usecases.SettingsQuery{Choices: choices, Defaults: cfg.Defaults, LinksMarked: plat.LinksMarked}
	network := host.NewNetwork(host.NetworkOptions{Namespace: plat.Namespace, Device: &n.plat.Device, Log: logs.Logger})
	n.server = joinServer(cfg, logs.Logger, &n.plat, version, func() bool { return settings.KillSwitchInNoSpace().AllowsRouter() })
	// What comes of it is logged, and in the status.
	n.server.Network = host.JoiningNetwork{Network: network, Follow: func(ctx context.Context) { _ = n.FollowKillSwitch(ctx) }}
	n.JoinCommands = &usecases.JoinCommands{Joins: joinFiles{cfg.folder(), &n.common}, Server: n.server, In: n.Spaces.All, Log: logs.Logger,
		KillSwitch: host.NewKillSwitch(&n.plat.Device, network, logs.Logger), Settings: settings, Subnets: plat.Subnets, Report: &n.report}
	n.Spaces.GoOnIn = n.JoinCommands.GoOnIn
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
// returns ErrJoined once a [Node] can take over from the files.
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
	switch joined, quit := n.Run(ctx); {
	case quit:
		return ErrQuit
	case n.Next() != (netmap.SpaceID{}):
		return ErrSwitched
	case joined:
		return ErrJoined
	}
	return nil
}

// Ended is Node.Ended.
func (n *Newcomer) Ended(ctx context.Context, err error) error {
	return n.switched(ctx, err, n.Next(), func() error { return nil })
}

// switched has the space next in place of the one that ran, then has begin do the rest. An
// error leaves the files as they are, for the service to go on from.
func (n *common) switched(ctx context.Context, err error, next netmap.SpaceID, begin func() error) error {
	if !errors.Is(err, ErrSwitched) {
		return err
	}
	err = n.cfg.folder().Switch(next)
	if err == nil {
		err = begin()
	}
	if err != nil {
		n.logs.Error("switching to another space failed: the service goes on from the files as they are", "err", err)
	}
	if ctx.Err() != nil {
		return nil // the service was told to stop
	}
	return ErrSwitched
}

type spaceFiles struct{ cfg Config }

func (f spaceFiles) LeaveOther(id netmap.SpaceID) error {
	return f.cfg.folder().LeaveOther(id, f.cfg.blobDir())
}

type joinFiles struct {
	folder.Folder
	of *common
}

func (f joinFiles) Transports() []string {
	if f.of.cfg.builtin {
		return nil
	}
	return append([]string{}, f.of.cfg.Allowed.Transports...) // a config.json that is there stays as its owner wrote it
}

func (f joinFiles) Save(j *domain.Joining) error { return f.SaveJoinRecord(j.Record()) }

func (f joinFiles) MakeNode(j *domain.Joining, node netmap.NodeID, m *netmap.Map) error {
	cfg, log, r := f.of.cfg, f.of.logs, j.Record()
	if err := writeJoinedConfig(cfg.ConfigPath, r.Tunnel); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	choices, err := f.Choices()
	if err != nil {
		return err
	}
	if err := choices.Change(r.Choices(choices.Get())); err != nil {
		return err
	}
	if keepsConnect(cfg) {
		if err := f.of.plat.ConnectRecord.Save(true); err != nil {
			log.Error("this machine joins its space disconnected: thinkpol connect connects it", "err", err)
		}
	}
	if err := f.Folder.Save(folder.Space{Keys: NodeKeys{ID: node, Map: r.Map, WireGuard: r.WireGuard}, Trust: m.Trust(), Map: m.Bytes()}); err != nil {
		return err
	}
	if err := f.RemoveJoinRecord(); err != nil {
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

func (n *Newcomer) HandInMap(envelope []byte) (uint64, error) {
	if n.ofOther(n.Spaces, envelope) {
		return 0, domain.ErrSpaceNotActive
	}
	return 0, domain.ErrNoSpace
}

func (*Newcomer) WatchServers(context.Context, []netmap.NodeID, func(netmap.NodeID, blobs.ServerNews) error) error {
	return domain.ErrNoSpace
}
