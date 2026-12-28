package main

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

func init() {
	register(command{
		path:    "config init",
		args:    "[-config file] -mode tunnel|lan|-isolation supervisor|container [-allow list] [-transports list]",
		summary: "write this node's config.json, with every key that has a default but those the space may set, where there is none; as root or an administrator",
		run:     runConfigInit,
	})
}

func runConfigInit(_ context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("config init", flag.ContinueOnError)
	path := fs.String("config", agent.DefaultConfigPath, "the file to write")
	ci := agent.BindInitFlags(fs)
	if err := parseFlags(fs, e, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errUsage
	}
	if err := agent.InitConfig(*path, ci); err != nil {
		return inputAt(err, nil, []string{filepath.Dir(*path)})
	}
	_, err := fmt.Fprintf(e.stdout, "wrote %s\n", *path)
	return err
}
