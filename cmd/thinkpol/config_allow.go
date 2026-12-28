package main

import (
	"context"
	"flag"
	"fmt"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

func init() {
	register(command{
		path: "config allow",
		args: "[-config file] [[+]<switches>|none]",
		summary: "print what config.json lets the map turn on, comma-separated: ingress, relay, egress, or the mode of a node that doesn't run closed off, which can't have egress; " +
			"or set it to those switches and no others, or with a plus before them (+ingress,relay) allow these too, " +
			"which the service follows from its next start; as root or an administrator",
		run: runConfigAllow,
	})
}

func runConfigAllow(_ context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("config allow", flag.ContinueOnError)
	path := fs.String("config", agent.DefaultConfigPath, "the node's config.json")
	if err := parseFlags(fs, e, args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return errUsage
	}
	allowed, err := agent.AllowInConfig(*path, fs.Arg(0))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(e.stdout, allowed)
	return err
}
