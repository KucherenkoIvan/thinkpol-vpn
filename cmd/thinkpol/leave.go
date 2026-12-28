package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
)

func init() {
	register(command{
		path: "leave",
		args: "[-socket path] [-yes] [<name or id>]",
		summary: "take this machine out of a space, after asking: its keys, the map and your choices there are removed. Out of the active one, or without a name, " +
			"the kill switch goes off too, and the service waits for thinkpol join or thinkpol space. The admin isn't told",
		// Ctrl-C at the question ends it.
		ownsSignals: true,
		run:         runLeave,
	})
}

func runLeave(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("leave")
	yes := cmd.Bool("yes", false, "don't ask")
	c, err := cmd.dial(e, args, func(fs *flag.FlagSet) bool { return fs.NArg() <= 1 })
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	id, active := "", true
	if cmd.NArg() == 1 {
		s, err := findSpace(ctx, c, cmd.Arg(0))
		if err != nil {
			return err
		}
		id, active = s.GetId(), s.GetActive()
	}
	question := "This machine forgets its keys, and the kill switch goes off. Coming back takes a new join link. Leave the space? [y/N] "
	if !active {
		question = "This machine forgets its keys of that space. Coming back takes a new join link. Leave it? [y/N] "
	}
	if !*yes && !confirm(e, question) {
		return errors.New("nothing changed")
	}
	if err := c.Leave(ctx, id); err != nil {
		return printOutcome(ctx, e, c, nil, err)
	}
	if !active {
		_, err = fmt.Fprintln(e.stdout, "ok")
		return err
	}
	_, err = fmt.Fprintln(e.stdout, "This machine is in no space now, and traffic goes direct. `thinkpol join <join link>` joins one.")
	return err
}
