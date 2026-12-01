package main

import (
	"context"
	"flag"
	"fmt"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
)

func init() {
	register(command{
		path:    "dev netns",
		summary: "development tooling: say whether this is the host's network namespace, as container isolation tells it",
		hidden:  true,
		run:     runDevNetns,
	})
}

func runDevNetns(_ context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("dev netns", flag.ContinueOnError)
	if err := parseFlags(fs, e, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errUsage
	}
	answer := "not host"
	if supervisor.InInitialNetns() {
		answer = "host"
	}
	_, err := fmt.Fprintln(e.stdout, answer)
	return err
}
