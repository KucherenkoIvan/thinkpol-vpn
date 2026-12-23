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
		args: "[-config file] [up's flags]",
		summary: "read config.json and the flags as up would, and exit 78 on what up refuses in them; run it where the node runs (a container's server: in its container). " +
			"Not checked: the keys, the map, preferences.pb, and the rest of the host (capabilities, sysctls, ports, another agent)",
		run: runConfigCheck,
	})
}

// Variables so that tests can fake the host.
var (
	supportedMode = agent.Supported
	checkConfined = supervisor.CheckConfined
)

func runConfigCheck(_ context.Context, e env, args []string) error {
	cfg, err := upConfig("config check", e, args)
	if err != nil {
		return err
	}
	if err := supportedMode(cfg.Mode, cfg.RouteScope); err != nil {
		return &agent.ConfigError{Err: err}
	}
	if err := agent.CheckIsolation(cfg, checkConfined); err != nil {
		return err
	}
	_, err = fmt.Fprintln(e.stdout, "ok")
	return err
}
