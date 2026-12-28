package main

import (
	"context"
	"errors"
	"fmt"
)

func init() {
	register(command{
		path: "leave",
		args: "[-socket path] [-yes]",
		summary: "take this machine out of its space, after asking: the kill switch goes off, and its keys, the map and your choices are removed; " +
			"the service goes on and waits for thinkpol join. The admin isn't told",
		// Ctrl-C at the question ends it.
		ownsSignals: true,
		run:         runLeave,
	})
}

func runLeave(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("leave")
	yes := cmd.Bool("yes", false, "don't ask")
	c, err := cmd.dial(e, args, noArgs)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if !*yes && !confirm(e, "This machine forgets its keys, and the kill switch goes off. Coming back takes a new join link. Leave the space? [y/N] ") {
		return errors.New("nothing changed")
	}
	if err := c.Leave(ctx); err != nil {
		return printOutcome(ctx, e, c, nil, err)
	}
	_, err = fmt.Fprintln(e.stdout, "This machine is in no space now, and traffic goes direct. `thinkpol join <join link>` joins one.")
	return err
}
