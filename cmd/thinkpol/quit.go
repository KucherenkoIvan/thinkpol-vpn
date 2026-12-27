package main

import (
	"context"
	"fmt"
)

func init() {
	register(command{
		path:    "quit",
		args:    "[-socket path]",
		summary: "turn the kill switch off, disconnect this device and end the service, with traffic going direct; it stays down until thinkpol start or the machine's restart",
		run:     runQuit,
	})
}

func runQuit(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("quit")
	c, err := cmd.dial(e, args, noArgs)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if err := c.Quit(ctx); err != nil {
		return printOutcome(ctx, e, c, nil, err)
	}
	_, err = fmt.Fprintln(e.stdout, "the service has ended and the kill switch is off: traffic goes direct. `thinkpol start` starts it")
	return err
}
