package main

import (
	"context"
	"flag"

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

var modes = map[string]localapiv1.Mode{
	"tunnel": localapiv1.Mode_MODE_TUNNEL,
	"lan":    localapiv1.Mode_MODE_LAN,
}

func runMode(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("mode")
	c, err := cmd.dial(e, args, func(fs *flag.FlagSet) bool {
		return fs.NArg() == 0 || fs.NArg() == 1 && modes[fs.Arg(0)] != localapiv1.Mode_MODE_UNSPECIFIED
	})
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if cmd.NArg() == 0 {
		return printOption(ctx, e, c, "mode", "mode", func(st *localapiv1.Status) string {
			for name, m := range modes {
				if m == st.GetMode() {
					return name
				}
			}
			return "unknown"
		})
	}
	st, err := c.SetMode(ctx, modes[cmd.Arg(0)])
	return printOutcome(ctx, e, c, st, err)
}
