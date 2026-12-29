//go:build linux && !android

package main

import (
	"context"
	"log/slog"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/outlet"
)

func init() {
	register(command{
		path:    "outlet",
		summary: "open members' connections to the internet on an exit node that somebody works on (started by thinkpol, never by hand)",
		hidden:  true,
		run: func(_ context.Context, e env, args []string) error {
			if len(args) != 0 {
				return errUsage
			}
			return outlet.Run(slog.New(slog.NewTextHandler(e.stderr, nil)))
		},
	})
}
