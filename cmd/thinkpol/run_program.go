//go:build linux && !android

package main

import (
	"context"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
)

func init() {
	register(command{
		path:    program.ConfinedCommand,
		args:    "<path>",
		summary: "become a transport's program, confined (started by the agent, never by hand)",
		hidden:  true,
		run: func(_ context.Context, _ env, args []string) error {
			if len(args) != 1 {
				return errUsage
			}
			return program.RunConfined(args[0])
		},
	})
}
