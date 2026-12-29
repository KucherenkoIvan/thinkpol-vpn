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

	"github.com/KucherenkoIvan/go-kernel/config"
	"github.com/KucherenkoIvan/go-kernel/grpckit"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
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

// A variable too: gRPC takes a logger only before its first connection.
var setGRPCLogger = grpckit.SetGRPCLogger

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
	setGRPCLogger(logs.Logger)
	plat, err := runPlatform()
	if err != nil {
		return err
	}
	if err := routesSites(); err == nil {
		plat.RoutesSites, plat.OpenSites = true, openSites
	} else {
		logs.Info("rules by name decide no connection here", "err", err)
	}
	run := localapi.Run{Config: cfg, Logs: logs, Trace: trace, Version: resolveVersion()}
	for {
		if err := agent.PutInPlace(run.Config, logs.Logger); err != nil {
			return inputError{err}
		}
		if agent.OutsideSpace(run.Config) {
			err = run.Newcomer(ctx, plat)
		} else {
			err = runNode(ctx, run, plat)
		}
		if !errors.Is(err, agent.ErrRestart) {
			return upEnded(run.Config, agent.HostConnectRecord(), err)
		}
		trace.LastRun = domain.LastRun{} // it may have been in another space
		if run.Config, err = configOfStart(e, args, trace); err != nil {
			return err
		}
	}
}

func runNode(ctx context.Context, run localapi.Run, plat agent.Platform) error {
	cfg := run.Config
	reload := make(chan os.Signal, 1)
	signal.Notify(reload, syscall.SIGHUP)
	defer signal.Stop(reload)
	// By hand it is an error to see at once.
	for cfg.Service && agent.AwaitsMap(cfg) {
		run.Logs.Info("no map yet: waiting for the first one, then a reload")
		select {
		case <-reload:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	node, err := agent.Prepare(cfg, run.Logs, plat)
	if err != nil {
		return inputAt(err, []string{cfg.MapPath()}, []string{cfg.DataDir, filepath.Join(cfg.DataDir, agent.SpaceDir), cfg.CacheDir})
	}
	return run.Node(ctx, node, reload)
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

// upEnded: under the service only a Quit returns nil (service.ExitStopped). The boot's
// connect choice goes with it, here where the local API can't record another: the next start
// does as connect-on-boot says.
func upEnded(cfg agent.Config, record folder.ConnectRecord, err error) error {
	err = agent.CleanStop(err)
	switch {
	case errors.Is(err, agent.ErrQuit):
		if cfg.Service {
			if err := record.Forget(); err != nil {
				slog.Error("the next start in this boot won't connect by itself, whatever connect-on-boot says", "err", err)
			}
		}
		return nil
	case err == nil && cfg.Service:
		return errStopped
	}
	return err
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
