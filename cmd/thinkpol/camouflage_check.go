package main

import (
	"context"
	"flag"
	"fmt"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
)

func init() {
	register(command{
		path: "camouflage check",
		args: "<site>",
		summary: "say whether a node on this machine can look like the site (it speaks TLS 1.3, its certificate verifies), " +
			"and print the address it was reached at and how far it is",
		run: runCamouflageCheck,
	})
}

func runCamouflageCheck(ctx context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("camouflage check", flag.ContinueOnError)
	if err := parseFlags(fs, e, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errUsage
	}
	target, away, err := reality.CheckSite(ctx, fs.Arg(0))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(e.stdout, "%s %s\n", target, away.Round(time.Millisecond))
	return err
}
