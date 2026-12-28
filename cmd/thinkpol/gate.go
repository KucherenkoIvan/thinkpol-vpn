//go:build linux && !android

package main

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/gate"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

func init() {
	register(command{
		path:    "gate",
		summary: "read what strangers send to this node's public ports (started by thinkpol, never by hand)",
		hidden:  true,
		run: func(_ context.Context, e env, args []string) error {
			if len(args) != 0 {
				return errUsage
			}
			log := slog.New(slog.NewTextHandler(e.stderr, nil))
			return gate.Run(log, func(options map[string]json.RawMessage) (*transport.Registry, error) {
				return agent.Transports(agent.TransportOptions{Options: options, Log: log})
			})
		},
	})
}
