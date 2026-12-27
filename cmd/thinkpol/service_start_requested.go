package main

import (
	"context"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
)

func init() {
	register(command{
		path:    "service start-requested",
		summary: "start the service for the member who connected to its start socket, which is the standard output; run by the service manager",
		hidden:  true,
		run: func(ctx context.Context, e env, args []string) error {
			if len(args) > 0 {
				return errUsage
			}
			return service.AnswerStart(ctx, e.stdout)
		},
	})
}
