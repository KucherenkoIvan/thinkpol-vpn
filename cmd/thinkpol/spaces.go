package main

import (
	"context"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
)

func init() {
	register(command{
		path:    "spaces",
		args:    "[-socket path]",
		summary: "list the spaces this machine is in, or was approved for: name, id, mode and which is active",
		run:     runSpaces,
	})
}

func runSpaces(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("spaces")
	c, err := cmd.dial(e, args, noArgs)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	st, err := c.Status(ctx)
	if err != nil {
		return err
	}
	return localapi.WriteSpaces(e.stdout, st.GetSpaces())
}
