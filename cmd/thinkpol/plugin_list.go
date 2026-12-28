package main

import (
	"context"
	"errors"
	"flag"
	"io/fs"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

func init() {
	register(command{
		path:    "plugin list",
		args:    "[-socket path]",
		summary: "list the transport plugins: version, whether each runs, how many links use it",
		run:     runPluginList,
	})
}

func runPluginList(ctx context.Context, e env, args []string) error {
	st, serviceErr := pluginStatus(ctx, newAPICommand("plugin list"), e, args, noArgs)
	if serviceErr != nil && localapi.RefusalIn(serviceErr).Code != localapi.ServiceDown {
		return serviceErr
	}
	installed, err := agent.InstalledPlugins()
	switch {
	case errors.Is(err, fs.ErrPermission) && serviceErr != nil:
		return serviceErr
	case errors.Is(err, fs.ErrPermission):
		installed = nil // the service says what it runs
	case err != nil:
		return err
	}
	return localapi.WritePlugins(e.stdout, installed, st)
}

func pluginStatus(ctx context.Context, cmd apiCommand, e env, args []string, argsOK func(*flag.FlagSet) bool) (*localapiv1.Status, error) {
	c, err := cmd.dial(e, args, argsOK)
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	return c.Status(ctx)
}
