package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"slices"
	"strings"

	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

func init() {
	register(command{
		path: "transport",
		args: "[-socket path] [<server> automatic|off|<transport>...]",
		summary: "show how each server this device links to is reached, or set it: the transports to try, in this order " +
			"and no others; automatic, the space's order; off, no link to it (the last one off disconnects)",
		run: runTransport,
	})
}

func runTransport(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("transport")
	c, err := cmd.dial(e, args, func(fs *flag.FlagSet) bool { return fs.NArg() != 1 })
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	st, err := c.DeviceStatus(ctx)
	if err != nil {
		return err
	}
	server := cmd.Arg(0)
	for _, r := range st.GetEntryNodes() {
		if r.GetName() == server {
			server = r.GetNodeId()
		}
		if cmd.NArg() > 0 {
			continue
		}
		var order []string
		for _, t := range r.GetTransports() {
			text := t.GetTransport()
			if t.GetFallbackOnly() {
				text += " (fallback only)"
			}
			order = append(order, text)
		}
		choice := cmp.Or(strings.Join(r.GetChoice().GetOrder(), ", "), "automatic")
		if r.GetChoice().GetOff() {
			choice = "off"
		}
		if _, err := fmt.Fprintf(e.stdout, "%s: %s; the space's order: %s\n", r.GetName(), choice, strings.Join(order, ", ")); err != nil {
			return err
		}
	}
	if cmd.NArg() == 0 {
		return nil
	}
	choice := &localapiv1.TransportChoice{}
	switch picked := cmd.Args()[1:]; {
	case slices.Equal(picked, []string{"off"}):
		choice.Off = true
	case !slices.Equal(picked, []string{"automatic"}):
		choice.Order = picked
	}
	st, err = c.SetTransports(ctx, server, choice)
	return printOutcome(ctx, e, c, st, err)
}
