package main

import (
	"context"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

func init() {
	register(command{
		path:    "kill-switch",
		args:    "[-socket path] [on|off]",
		summary: "show or set the kill switch: while it is on and the node isn't connected, nothing leaves but traffic to the entry nodes (off by default; at once); " + agent.KillSwitchStopNote,
		run:     runKillSwitch,
	})
}

func runKillSwitch(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("kill-switch")
	c, err := cmd.dial(e, args, onOffArgs)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if cmd.NArg() == 0 {
		return printOption(ctx, e, c, "kill-switch", "kill_switch", func(st *localapiv1.Status) string { return localapi.KillSwitchText(st.GetKillSwitch()) })
	}
	st, err := c.SetKillSwitch(ctx, cmd.Arg(0) == "on")
	return printOutcome(ctx, e, c, st, err)
}
