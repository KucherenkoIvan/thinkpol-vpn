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
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// ErrJoined ends a Newcomer's adapter: the machine is in a space now.
var ErrJoined = errors.New("agent: joined a space")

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
	none := &Node{cfg: cfg, logs: logs, plat: plat, report: report{isolation: cfg.Isolation, mode: domain.Settle(domain.Choices{}, cfg.Defaults, domain.Choices{}).Mode,
		killSwitch: KillSwitchStatus{Error: KillSwitchNotApplied}}}
	server := joinServer(cfg, logs.Logger, &none.plat, version)
	n := &Newcomer{none: none, server: server, JoinCommands: &usecases.JoinCommands{Joins: joinFiles{cfg.folder(), none}, Server: server, Log: logs.Logger}}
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

func (*Newcomer) Connect(context.Context) error                { return domain.ErrNoSpace }
func (*Newcomer) Disconnect(context.Context) error             { return domain.ErrNoSpace }
func (*Newcomer) SetSplitTunnel(context.Context, string) error { return domain.ErrNoSpace }
func (*Newcomer) SetExit(context.Context, string) error        { return domain.ErrNoSpace }
func (*Newcomer) SetTransports(context.Context, netmap.NodeID, TransportChoice) error {
	return domain.ErrNoSpace
}
func (*Newcomer) SetConnectOnBoot(bool) error                          { return domain.ErrNoSpace }
func (*Newcomer) SetKillSwitch(context.Context, bool) error            { return domain.ErrNoSpace }
func (*Newcomer) SetAllowLocalNetwork(context.Context, bool) error     { return domain.ErrNoSpace }
func (*Newcomer) SetMode(context.Context, domain.Mode) error           { return domain.ErrNoSpace }
func (*Newcomer) SetAddressRules(context.Context, []netmap.Rule) error { return domain.ErrNoSpace }
func (*Newcomer) HandInMap([]byte) (uint64, error)                     { return 0, domain.ErrNoSpace }

func (*Newcomer) WatchServers(context.Context, []netmap.NodeID, func(netmap.NodeID, blobs.ServerNews) error) error {
	return domain.ErrNoSpace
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
	return domain.ErrAlreadyInSpace
}
