package main

import (
	"context"
	"flag"
	"fmt"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

func init() {
	register(command{
		path:    "config init",
		args:    "[-state dir] -mode tunnel|network|server [-roles list] [-transports list] [-isolation container|supervisor]",
		summary: "write this node's config.json, with every key that has a default, where there is none; as root",
		run:     runConfigInit,
	})
}

func runConfigInit(_ context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("config init", flag.ContinueOnError)
	dir := fs.String("state", agent.DefaultStateDir, "the state directory to write config.json into")
	ci := agent.BindInitFlags(fs)
	if err := parseFlags(fs, e, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errUsage
	}
	path, err := agent.InitConfig(*dir, ci)
	if err != nil {
		return inputAt(err, nil, []string{*dir})
	}
	_, err = fmt.Fprintf(e.stdout, "wrote %s\n", path)
	return err
}
