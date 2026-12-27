package main

import (
	"context"
	"flag"
	"fmt"

	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

func init() {
	register(command{
		path: "mode",
		args: "[-socket path] [tunnel|lan]",
		summary: "show or set what goes through the space: the internet too (tunnel), or only what goes to its nodes (lan), " +
			"where the split tunnel, the address rules and the kill switch don't apply; a connected device stays so, with a short break",
		run: runMode,
	})
}

var modes = map[string]localapiv1.RouteScope{
	"tunnel": localapiv1.RouteScope_ROUTE_SCOPE_TUNNEL,
	"lan":    localapiv1.RouteScope_ROUTE_SCOPE_LAN,
}

func runMode(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("mode")
	c, err := cmd.dial(e, args, func(fs *flag.FlagSet) bool {
		return fs.NArg() == 0 || fs.NArg() == 1 && modes[fs.Arg(0)] != localapiv1.RouteScope_ROUTE_SCOPE_UNSPECIFIED
	})
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if cmd.NArg() == 0 {
		scope, err := c.RouteScope(ctx)
		if err != nil {
			return err
		}
		for name, s := range modes {
			if s == scope {
				_, err = fmt.Fprintf(e.stdout, "mode: %s\n", name)
			}
		}
		return err
	}
	st, err := c.SetRouteScope(ctx, modes[cmd.Arg(0)])
	return printOutcome(ctx, e, c, st, err)
}
