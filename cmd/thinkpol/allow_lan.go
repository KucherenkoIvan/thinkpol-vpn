package main

import (
	"context"
	"fmt"
)

func init() {
	register(command{
		path:    "allow-lan",
		args:    "[-socket path] [on|off]",
		summary: "show or set whether the LAN goes direct, past the kill switch too: the private subnets the device is on; not its DNS while the kill switch is on and the tunnel is down (off by default; at once)",
		run:     runAllowLAN,
	})
}

func runAllowLAN(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("allow-lan")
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
		_, err = fmt.Fprintf(e.stdout, "allow-lan: %s\n", onOff(k.GetAllowLan()))
		return err
	}
	st, err := c.SetAllowLAN(ctx, cmd.Arg(0) == "on")
	return printOutcome(ctx, e, c, st, err)
}
