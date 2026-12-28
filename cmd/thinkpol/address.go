package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

func init() {
	register(command{
		path: "address",
		args: "[-socket path] [<address, prefix or site> direct|tunnel|block|remove]",
		summary: "list this device's own rules for addresses, and on a phone for sites by name, or change one: around the tunnel (direct), through the exit in use (tunnel), or nowhere (block), " +
			"whatever the split tunnel says; the first that matches decides, and a new one goes before those that hold it, and sites before addresses. " +
			"Once one is set, they stand in for config.json's defaults.routing_rules",
		run: runAddress,
	})
}

var addressActions = map[string]localapiv1.AddressAction{
	"direct": localapiv1.AddressAction_ADDRESS_ACTION_DIRECT,
	"tunnel": localapiv1.AddressAction_ADDRESS_ACTION_TUNNEL,
	"block":  localapiv1.AddressAction_ADDRESS_ACTION_BLOCK,
	"remove": localapiv1.AddressAction_ADDRESS_ACTION_UNSPECIFIED,
}

func runAddress(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("address")
	c, err := cmd.dial(e, args, func(fs *flag.FlagSet) bool {
		_, known := addressActions[fs.Arg(1)]
		return fs.NArg() == 0 || fs.NArg() == 2 && known
	})
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	own, err := c.AddressRules(ctx)
	if err != nil {
		return err
	}
	if cmd.NArg() == 2 {
		if own, err = localapi.ChangeAddressRule(own, cmd.Arg(0), addressActions[cmd.Arg(1)]); err != nil {
			return err
		}
		st, err := c.SetAddressRules(ctx, own)
		if err != nil {
			return printOutcome(ctx, e, c, st, err)
		}
		own = st.GetAddressRules()
	}
	for _, r := range own {
		for name, a := range addressActions {
			if a == r.GetAction() {
				if _, err := fmt.Fprintf(e.stdout, "%s %s\n", cmp.Or(r.GetName(), r.GetPrefix()), name); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
