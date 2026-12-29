package main

import (
	"context"
	"runtime"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
)

func init() {
	register(command{
		path:    "report",
		args:    "[-socket path]",
		summary: "print what to send to whoever helps you: the status, a joining, the log; no keys, join links or public addresses",
		run:     runReport,
	})
}

func runReport(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("report")
	if err := parseFlags(cmd.FlagSet, e, args); err != nil {
		return err
	}
	if !noArgs(cmd.FlagSet) {
		return errUsage
	}
	return localapi.Report{Socket: *cmd.socket, Command: resolveVersion(), System: systemVersion() + " " + runtime.GOARCH, Service: service.HostService, Words: said}.Write(ctx, e.stdout)
}
