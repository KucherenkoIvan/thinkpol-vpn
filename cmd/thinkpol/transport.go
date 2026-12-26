package main

import (
	"context"
	"flag"
	"fmt"
	"strings"
)

func init() {
	register(command{
		path: "transport",
		args: "[-socket path] [<server> <name>|auto]",
		summary: "show the transports to each server this device links to, in the order they are tried, " +
			"or put one first (auto: the space's order)",
		run: runTransport,
	})
}

func runTransport(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("transport")
	c, err := cmd.dial(e, args, func(fs *flag.FlagSet) bool { return fs.NArg() == 0 || fs.NArg() == 2 && fs.Arg(1) != "" })
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	st, err := c.DeviceStatus(ctx)
	if err != nil {
		return err
	}
	server, transport := cmd.Arg(0), cmd.Arg(1)
	for _, r := range st.GetRelays() {
		if r.GetName() == server {
			server = r.GetNodeId()
		}
		if cmd.NArg() > 0 {
			continue
		}
		var order []string
		for _, t := range r.GetTransports() {
			text := t.GetTransport()
			switch {
			case t.GetFallbackOnly():
				text += " (fallback only)"
			case text == r.GetPicked():
				text += " (picked)"
			}
			order = append(order, text)
		}
		if _, err := fmt.Fprintf(e.stdout, "%s: %s\n", r.GetName(), strings.Join(order, ", ")); err != nil {
			return err
		}
	}
	if cmd.NArg() == 0 {
		return nil
	}
	if transport == "auto" {
		transport = ""
	}
	st, err = c.SetTransport(ctx, server, transport)
	return printOutcome(ctx, e, c, st, err)
}
