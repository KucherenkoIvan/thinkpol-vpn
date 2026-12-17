package main

import (
	"context"
	"fmt"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
)

func init() {
	register(command{
		path: "config check",
		args: "[-state dir] [up's flags]",
		summary: "read config.json and the flags as up would, and exit 78 on what up refuses in them; run it where the node runs (a container's server: in its container). " +
			"Not checked: the keys, the map, device.json, and the rest of the host (capabilities, sysctls, ports, another agent)",
		run: runConfigCheck,
	})
}

// What config check asks of the host it runs on (a test's: fakes): whether
// its OS runs a node in the mode, and whether this is a container.
var (
	supportedMode = agent.Supported
	checkConfined = supervisor.CheckConfined
)

func runConfigCheck(_ context.Context, e env, args []string) error {
	cfg, err := upConfig("config check", e, args)
	if err != nil {
		return err
	}
	if err := supportedMode(cfg.Mode); err != nil {
		return &agent.ConfigError{Err: err}
	}
	if err := agent.CheckIsolation(cfg, checkConfined); err != nil {
		return err
	}
	_, err = fmt.Fprintln(e.stdout, "ok")
	return err
}
