package localapi

import (
	"context"
	"os"

	"github.com/KucherenkoIvan/go-kernel/app"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
)

// Run runs a node, or a machine that joins a space, with its local API beside it: what
// `thinkpol up` and the core of the Android app (mobile/) have alike.
type Run struct {
	Config agent.Config
	Logs   agent.Logs
	// Trace is the previous run's; its zero value is none.
	Trace *agent.CrashTrace
	// Version is this binary's.
	Version string
}

// Node runs n until ctx ends, the member quits (agent.ErrQuit), leaves (agent.ErrLeft) or
// switches the space (agent.ErrSwitched), or it fails. reload makes it
// read the map file at once.
func (r Run) Node(ctx context.Context, n *agent.Node, reload <-chan os.Signal) error {
	if err := n.KeepLastRun(r.Trace); err != nil {
		return err
	}
	adapters, err := n.Adapters(reload)
	if err != nil {
		return err
	}
	return n.Ended(ctx, r.run(ctx, adapters, Options{
		Device: n.DeviceCommands, Join: n.Joins, Spaces: n.Spaces, Quit: n.Quit, SetKillSwitch: n.SetKillSwitch,
		Status: n.Status, Diagnose: n.Diagnose, HandInMap: n.HandInMap, WatchServers: n.WatchServers,
	}))
}

// Newcomer ends with agent.ErrJoined once the machine is in a space, or agent.ErrSwitched.
func (r Run) Newcomer(ctx context.Context, plat agent.Platform) error {
	n, err := agent.PrepareNewcomer(r.Config, r.Logs, plat, r.Version)
	if err != nil {
		return err
	}
	if err := n.KeepLastRun(r.Trace); err != nil {
		return err
	}
	adapters, err := n.Adapters()
	if err != nil {
		return err
	}
	return n.Ended(ctx, r.run(ctx, adapters, Options{
		Device: &usecases.DeviceCommands{}, Join: n.JoinCommands, Spaces: n.Spaces, Quit: n.Quit, SetKillSwitch: n.SetKillSwitch,
		Status: n.Status, Diagnose: n.Diagnose, HandInMap: n.HandInMap, WatchServers: n.WatchServers,
	}))
}

func (r Run) run(ctx context.Context, adapters []app.Adapter, o Options) error {
	if r.Config.APISocket != "" {
		o.Socket, o.Group, o.Version = r.Config.APISocket, r.Config.APIGroup, r.Version
		o.Logs, o.Log = r.Logs.Ring, r.Logs.With("component", "local API")
		adapters = append(adapters, Adapter(o))
	}
	return app.RunWith(ctx, app.Options{Logger: r.Logs.Logger}, adapters...)
}
