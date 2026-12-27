package main

import (
	"context"
	"fmt"
)

func init() {
	register(command{
		path:    "local-network",
		args:    "[-socket path] [on|off]",
		summary: "show or set whether the local network goes direct, past the kill switch too: the private subnets the device is on; not its DNS while the kill switch is on and the tunnel is down (off by default; at once)",
		run:     runAllowLocalNetwork,
	})
}

func runAllowLocalNetwork(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("local-network")
	c, err := cmd.dial(e, args, onOffArgs)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if cmd.NArg() == 0 {
		k, err := c.KillSwitch(ctx)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(e.stdout, "local-network: %s\n", onOff(k.GetAllowLocalNetwork()))
		return err
	}
	st, err := c.SetAllowLocalNetwork(ctx, cmd.Arg(0) == "on")
	return printOutcome(ctx, e, c, st, err)
}
