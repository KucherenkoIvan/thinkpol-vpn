package main

import (
	"context"

	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

func init() {
	register(command{
		path:    "connect-on-boot",
		args:    "[-socket path] [on|off]",
		summary: "show or set whether the service connects this device at boot (off by default; from the next boot, or the next start after a quit)",
		run:     runConnectOnBoot,
	})
}

func runConnectOnBoot(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("connect-on-boot")
	c, err := cmd.dial(e, args, onOffArgs)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if cmd.NArg() == 0 {
		return printOption(ctx, e, c, "connect-on-boot", "connect_on_boot", func(st *localapiv1.Status) string { return onOff(st.GetConnectOnBoot()) })
	}
	st, err := c.SetConnectOnBoot(ctx, cmd.Arg(0) == "on")
	return printOutcome(ctx, e, c, st, err)
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}
