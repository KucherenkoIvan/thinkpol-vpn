package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/KucherenkoIvan/go-kernel/app"
	"github.com/KucherenkoIvan/go-kernel/config"
	"github.com/KucherenkoIvan/go-kernel/grpckit"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

func init() {
	register(command{
		path:        "up",
		args:        "[-config file] [-data dir] [-cache dir] [-map file] [-no-config] [flags]",
		summary:     "run this node from the keys and map in its data directory (each setting: its flag, else config.json's, else the default); exits 78 without a config.json, unless -no-config is given or the machine is in no space yet: then it waits for thinkpol join",
		ownsSignals: true,
		run:         runUp,
	})
}

// A variable so that tests can use their own file.
var crashTracePath = agent.CrashTracePath

func runUp(ctx context.Context, e env, args []string) error {
	// First: under the service stderr is the crash trace file,
	// holding the previous run's trace until the node has it.
	errFile, _ := e.stderr.(*os.File)
	trace, err := agent.TakeCrashTrace(crashTracePath(), errFile)
	if err != nil {
		return err
	}
	cfg, err := configOfStart(e, args, trace)
	if err != nil {
		return err
	}
	logs, err := agent.NewLogs(cfg.LogLevel, trace.LogOutput(e.stderr, cfg.Service))
	if err != nil {
		return err
	}
	// nsthread logs through slog's default.
	slog.SetDefault(logs.Logger)
	// gRPC's errors would go to stderr: under the service the crash trace.
	grpckit.SetGRPCLogger(logs.Logger)
	plat, err := runPlatform()
	if err != nil {
		return err
	}
	for {
		run := runNode
		if agent.OutsideSpace(cfg) {
			run = runNewcomer
		}
		err := run(ctx, cfg, logs, plat, trace)
		switch {
		case errors.Is(err, agent.ErrLeft):
			trace.LastRun = domain.LastRun{} // it was in that space
		case !errors.Is(err, agent.ErrJoined):
			return upEnded(cfg, err)
		}
		// A start from the files, as any other: joining wrote them, leaving removed them.
		if cfg, err = configOfStart(e, args, trace); err != nil {
			return err
		}
	}
}

// runNode ends with agent.ErrLeft once the machine is in no space.
func runNode(ctx context.Context, cfg agent.Config, logs agent.Logs, plat agent.Platform, trace *agent.CrashTrace) error {
	reload := make(chan os.Signal, 1)
	signal.Notify(reload, syscall.SIGHUP)
	defer signal.Stop(reload)
	// By hand it is an error to see at once.
	for cfg.Service && agent.AwaitsMap(cfg) {
		logs.Info("no map yet: waiting for the first one, then a reload")
		select {
		case <-reload:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	node, err := agent.Prepare(cfg, logs, plat)
	if err != nil {
		return inputAt(err, []string{cfg.MapPath()}, []string{cfg.DataDir, filepath.Join(cfg.DataDir, agent.SpaceDir), cfg.CacheDir})
	}
	if err := node.KeepLastRun(trace); err != nil {
		return err
	}
	adapters, err := node.Adapters(reload)
	if err != nil {
		return err
	}
	if cfg.APISocket != "" {
		adapters = append(adapters, apiAdapter(cfg, logs, localapi.Options{
			Device: node.DeviceCommands, Join: &usecases.JoinCommands{Member: node.Member}, Quit: node.Quit,
			Status: node.Status, Diagnose: node.Diagnose, HandInMap: node.HandInMap, WatchServers: node.WatchServers,
		}))
	}
	return app.RunWith(ctx, app.Options{Logger: logs.Logger}, adapters...)
}

// configOfStart also drops the trace, before anything else can fail or panic, of a node that
// keeps none: its error would be added to it.
func configOfStart(e env, args []string, trace *agent.CrashTrace) (agent.Config, error) {
	cfg, err := upConfig("up", e, args)
	derr := trace.KeepIf(agent.KeepsCrashTrace(cfg))
	switch {
	case derr == nil:
		return cfg, err
	// derr decides the exit: -h (0) or a usage error (64) would hide
	// it, exiting as if the trace were kept.
	case err == nil || errors.Is(err, flag.ErrHelp) || errors.Is(err, errUsagePrinted) || errors.Is(err, errUsage):
		return cfg, derr
	}
	return cfg, fmt.Errorf("%w; and %v", derr, err)
}

// errStopped is a clean stop under the service that nobody quit: the service
// manager starts the agent again, unless it is the one that stopped it.
var errStopped = errors.New("stopped")

// upEnded: under the service only a Quit returns nil (service.ExitStopped).
func upEnded(cfg agent.Config, err error) error {
	err = agent.CleanStop(err)
	switch {
	case errors.Is(err, agent.ErrQuit):
		return nil
	case err == nil && cfg.Service:
		return errStopped
	}
	return err
}

func apiAdapter(cfg agent.Config, logs agent.Logs, o localapi.Options) app.Adapter {
	o.Socket, o.Group, o.Version = cfg.APISocket, cfg.APIGroup, resolveVersion()
	o.Logs, o.Log = logs.Ring, logs.With("component", "local API")
	return localapi.Adapter(o)
}

// runNewcomer ends with agent.ErrJoined once the machine is in a space.
func runNewcomer(ctx context.Context, cfg agent.Config, logs agent.Logs, plat agent.Platform, trace *agent.CrashTrace) error {
	n, err := agent.PrepareNewcomer(cfg, logs, plat, resolveVersion())
	if err != nil {
		return err
	}
	if err := n.KeepLastRun(trace); err != nil {
		return err
	}
	adapters, err := n.Adapters()
	if err != nil {
		return err
	}
	return app.RunWith(ctx, app.Options{Logger: logs.Logger}, append(adapters, apiAdapter(cfg, logs, localapi.Options{
		Device: &usecases.DeviceCommands{}, Join: n.JoinCommands, Quit: n.Quit,
		Status: n.Status, Diagnose: n.Diagnose, HandInMap: n.HandInMap, WatchServers: n.WatchServers,
	}))...)
}

func upConfig(name string, e env, args []string) (agent.Config, error) {
	cfg := agent.DefaultConfig()
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	if err := config.BindFlags(fs, &cfg); err != nil {
		return cfg, err
	}
	cf := agent.BindConfigFlags(fs)
	if err := parseFlags(fs, e, args); err != nil {
		return cfg, err
	}
	if fs.NArg() > 0 {
		return cfg, errUsage
	}
	if err := agent.ApplySettings(&cfg, cf); err != nil {
		return cfg, inputAt(err, []string{cfg.ConfigPath}, nil)
	}
	return cfg, config.Validate(&cfg)
}
