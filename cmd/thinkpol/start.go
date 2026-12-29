package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
)

func init() {
	register(command{
		path:    "start",
		summary: "start the installed service if it is down; after a quit it connects only with connect-on-boot on; for the thinkpol group, no root needed",
		run:     runStart,
	})
}

func runStart(ctx context.Context, e env, args []string) error {
	flags := flag.NewFlagSet("start", flag.ContinueOnError)
	if err := parseFlags(flags, e, args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return errUsage
	}
	err := service.RequestStart(ctx)
	if errors.Is(err, fs.ErrPermission) {
		return inputError{err} // exits 77
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(e.stdout, "ok")
	return err
}
