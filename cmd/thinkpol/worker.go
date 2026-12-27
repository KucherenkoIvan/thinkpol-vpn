package main

import (
	"context"
	"flag"
	"log/slog"

	"github.com/KucherenkoIvan/go-kernel/observability"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func init() {
	register(command{
		path:    "worker",
		args:    "-space <id> [-log-level level]",
		summary: "run one space's worker (started by the supervisor, never by hand)",
		hidden:  true,
		run:     runWorker,
	})
}

func runWorker(ctx context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("worker", flag.ContinueOnError)
	space := fs.String("space", "", "the space's id, hex")
	logLevel := fs.String("log-level", "info", "the node's log level")
	if err := parseFlags(fs, e, args); err != nil {
		return err
	}
	if fs.NArg() > 0 || *space == "" {
		return errUsage
	}
	id, err := netmap.ParseSpaceID(*space)
	if err != nil {
		return err
	}
	level, err := observability.ParseLevel(*logLevel)
	if err != nil {
		return err
	}
	// The supervisor reads the worker's stderr into its space's log ring.
	log := slog.New(slog.NewTextHandler(e.stderr, &slog.HandlerOptions{Level: level}))
	plat, err := runPlatform()
	if err != nil {
		return err
	}
	return worker.Run(ctx, id, agent.ServeSpace(log, plat.WorkerHost))
}
