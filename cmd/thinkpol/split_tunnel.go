package main

import (
	"context"
	"flag"
	"fmt"
)

func init() {
	register(command{
		path: "split-tunnel",
		args: "[-socket path] [space|off|domestic-direct]",
		summary: "show or set what this device sends into the tunnel: what the space's rules say (space, the default), " +
			"everything but the local network (off), or that but the space's domestic addresses (domestic-direct)",
		run: runSplitTunnel,
	})
}

func runSplitTunnel(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("split-tunnel")
	c, err := cmd.dial(e, args, func(fs *flag.FlagSet) bool { return fs.NArg() <= 1 })
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if cmd.NArg() == 0 {
		v, err := c.SplitTunnel(ctx)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(e.stdout, "split-tunnel: %s\n", v)
		return err
	}
	st, err := c.SetSplitTunnel(ctx, cmd.Arg(0))
	return printOutcome(ctx, e, c, st, err)
}
