package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

func init() {
	register(command{
		path:    "spaces",
		args:    "[-socket path]",
		summary: "list the spaces this machine is in: name, id, mode and which is active",
		run:     runSpaces,
	})
	register(command{
		path:    "space",
		args:    "[-socket path] <name or id>",
		summary: "switch to another space that this machine is in; the kill switch holds meanwhile, and a joining that is under way is given up",
		run:     runSpace,
	})
}

func runSpaces(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("spaces")
	c, err := cmd.dial(e, args, noArgs)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	st, err := c.Status(ctx)
	if err != nil {
		return err
	}
	return localapi.WriteSpaces(e.stdout, st.GetSpaces())
}

func runSpace(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("space")
	c, err := cmd.dial(e, args, func(fs *flag.FlagSet) bool { return fs.NArg() == 1 })
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	s, err := findSpace(ctx, c, cmd.Arg(0))
	if err != nil {
		return err
	}
	if err := c.ActivateSpace(ctx, s.GetId()); err != nil {
		return printOutcome(ctx, e, c, nil, err)
	}
	st, err := comeBack(ctx, c, func(st *localapiv1.Status) bool { return st.GetSpaceId() == s.GetId() })
	return printOutcome(ctx, e, c, st, err)
}

func findSpace(ctx context.Context, c *localapi.Client, nameOrID string) (*localapiv1.Space, error) {
	st, err := c.Status(ctx)
	if err != nil {
		return nil, err
	}
	found := slices.DeleteFunc(st.GetSpaces(), func(s *localapiv1.Space) bool { return s.GetId() != nameOrID && s.GetName() != nameOrID })
	switch len(found) {
	case 0:
		return nil, &localapi.Refusal{Code: "unknown_space"}
	case 1:
		return found[0], nil
	}
	return nil, argsError{fmt.Errorf("%d spaces are called %q: name one by its id, from `thinkpol spaces`", len(found), nameOrID)}
}

// comeBackWithin is how long a service that goes on from its files may take to answer again.
// A variable so that tests needn't wait as long.
var comeBackWithin = 15 * time.Second

// comeBack waits for the service, which has ended for another space or for none, to be as.
func comeBack(ctx context.Context, c *localapi.Client, as func(*localapiv1.Status) bool) (*localapiv1.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, comeBackWithin)
	defer cancel()
	for {
		st, err := c.Status(ctx)
		if err == nil && as(st) {
			return st, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("the service hasn't come back as asked: `thinkpol status` shows how it is (%w)", cmp.Or(err, ctx.Err()))
		case <-time.After(100 * time.Millisecond):
		}
	}
}
