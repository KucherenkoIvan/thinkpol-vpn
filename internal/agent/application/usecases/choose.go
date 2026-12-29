package usecases

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// The errors of a choice are the domain's, for one that isn't to be had, the store's, which
// changed nothing, and the data plane's: the choice is stored, and in force once a retry
// succeeds. domain.ErrNotRunning is a stopped node, whose next start uses the choice.

func (c *DeviceCommands) SetSplitTunnel(ctx context.Context, splitTunnel string) error {
	return c.choose(ctx, func() (domain.Choices, error) { return domain.PickSplitTunnel(splitTunnel) }, c.layOut, "split_tunnel", splitTunnel)
}

// SetExit picks one of the exits that the section offers, or the space's choice (empty).
func (c *DeviceCommands) SetExit(ctx context.Context, exit string) error {
	return c.choose(ctx, func() (domain.Choices, error) { return domain.PickExit(c.Member.InUse(), exit) }, c.layOut, "exit", exit)
}

// SetAddressRules replaces the member's own rules: for prefixes, and for sites by name where
// the node can, to netmap.Direct, netmap.Block or rules.ToExit.
func (c *DeviceCommands) SetAddressRules(ctx context.Context, own []netmap.Rule) error {
	return ignoreUnavailable(c.choose(ctx, func() (domain.Choices, error) {
		if !c.RoutesSites && slices.ContainsFunc(own, func(r netmap.Rule) bool { return r.Match.Kind.ByName() }) {
			return domain.Choices{}, domain.ErrNamesUnsupported
		}
		return domain.Choices{AddressRules: &own}, nil
	}, c.layOut, "rules", len(own)))
}

// SetApps sets which apps use the tunnel, by package name; none is every app.
func (c *DeviceCommands) SetApps(ctx context.Context, names []string) error {
	return ignoreUnavailable(c.choose(ctx, func() (domain.Choices, error) {
		if !c.PicksApps {
			return domain.Choices{}, domain.ErrAppsUnsupported
		}
		return domain.PickApps(names)
	}, c.layOut, "apps", len(names)))
}

// SetMode sets what the device takes into the tunnel. One that is connected has a new data
// plane when it returns.
func (c *DeviceCommands) SetMode(ctx context.Context, mode domain.Mode) error {
	return ignoreUnavailable(c.choose(ctx, func() (domain.Choices, error) { return domain.PickMode(c.Member.Section(), mode) }, c.changeMode, "mode", mode))
}

// SetTransports sets how the entry node is dialed. Turning off the only one that is on is a
// Disconnect, and stores nothing.
func (c *DeviceCommands) SetTransports(ctx context.Context, entry netmap.NodeID, choice domain.TransportChoice) error {
	err := c.choose(ctx, func() (domain.Choices, error) {
		picked, last, err := c.Settings().Transports.PickTransports(c.Member.InUse(), entry, choice)
		if err == nil && last {
			err = errLastEntry
		}
		return picked, err
	}, func(ctx context.Context, _, after domain.Settings) error {
		c.Plane.Use(after)
		c.Plane.Apply(ctx, entry) // logged, retried and in the status
		return nil
	}, "entry_node", entry, "off", choice.Off, "transports", choice.Order)
	if errors.Is(err, errLastEntry) {
		return c.Disconnect(ctx)
	}
	return err
}

var errLastEntry = errors.New("agent: the only entry node that is on")

// SetKillSwitch and SetAllowLocalNetwork, whether the local network the device is on goes
// direct, past the kill switch too, are nil only when the kill switch is then as meant: in
// mode lan, not applied.
func (c *DeviceCommands) SetKillSwitch(ctx context.Context, on bool) error {
	return c.choose(ctx, func() (domain.Choices, error) { return domain.Choices{KillSwitch: &on}, nil }, nil, "kill_switch", on)
}

func (c *DeviceCommands) SetAllowLocalNetwork(ctx context.Context, on bool) error {
	return c.choose(ctx, func() (domain.Choices, error) { return domain.Choices{AllowLocalNetwork: &on}, nil }, nil, "allow_local_network", on)
}

// SetConnectOnBoot takes effect at the next boot, or the start after a quit: any other start
// in the same boot, and the running node, are left as they are. So it takes no turn.
func (c *DeviceCommands) SetConnectOnBoot(on bool) error {
	if err := c.Member.Asked(); err != nil {
		return err
	}
	_, err := c.store(func() (domain.Choices, error) { return domain.Choices{ConnectOnBoot: &on}, nil }, "connect_on_boot", on)
	return err
}

// ignoreUnavailable: a split tunnel the space can't build is news only to who picks it.
func ignoreUnavailable(err error) error {
	if errors.Is(err, domain.ErrSplitTunnelUnavailable) {
		return nil
	}
	return err
}

// choose has the node pick, store and follow a choice, which is the kill switch's alone if
// follow is nil; said is what the log says of it.
//
// The wait for the outcome ignores ctx, so the caller hears what happened. It is bounded by
// a file write, one LayOut or Apply (its OS routing table change has no deadline of its
// own; only the engine's Close ends it) or a disconnect and a connect, and the kill
// switch (on macOS several pfctl runs of up to the firewall's timeout each).
func (c *DeviceCommands) choose(ctx context.Context, pick func() (domain.Choices, error),
	follow func(ctx context.Context, before, after domain.Settings) error, said ...any) error {
	if err := c.Member.Asked(); err != nil {
		return err
	}
	done, err := c.take(ctx, func(ctx context.Context) error {
		before := c.Settings()
		after, err := c.store(pick, said...)
		if err != nil {
			return err
		}
		if follow != nil {
			err = follow(ctx, before, after)
		}
		c.Report.Took(after)
		if held := c.settle(ctx, follow == nil); follow == nil {
			err = held
		}
		return err
	})
	switch {
	case err == nil:
		return <-done
	case !errors.Is(err, domain.ErrNotRunning):
		return err
	}
	// No loop is left to take a turn, and the member's choice waits for the next start.
	if _, err := c.store(pick, said...); err != nil {
		return err
	}
	c.choosing.Lock()
	defer c.choosing.Unlock()
	c.Report.Took(c.Settings())
	return fmt.Errorf("%w: the choice is stored for its next start", err)
}

// store changes nothing on an error.
func (c *DeviceCommands) store(pick func() (domain.Choices, error), said ...any) (domain.Settings, error) {
	c.choosing.Lock()
	defer c.choosing.Unlock()
	change, err := pick()
	if err != nil {
		return domain.Settings{}, err
	}
	if err := c.Choices.Change(change); err != nil {
		return domain.Settings{}, err
	}
	if len(said) > 0 {
		c.Log.Info("the device's choice set", said...)
	}
	return c.showChosen(), nil
}

func (c *DeviceCommands) layOut(_ context.Context, _, after domain.Settings) error {
	c.Plane.Use(after)
	err := c.Plane.LayOut()
	switch {
	case err == nil:
		return nil
	case errors.Is(err, rules.ErrSplitTunnelUnavailable):
		return domain.ErrSplitTunnelUnavailable
	case errors.Is(err, ports.ErrSplitTunnelIncomplete):
		return fmt.Errorf("%w: %w", domain.ErrSplitTunnelIncomplete, err)
	}
	return fmt.Errorf("%w: %w", domain.ErrSplitTunnelNotEnforced, err)
}

// changeMode leaves the kill switch as meant for the new mode after a start that fails.
func (c *DeviceCommands) changeMode(ctx context.Context, before, after domain.Settings) error {
	if after.Mode == before.Mode {
		return c.layOut(ctx, before, after)
	}
	step := c.Conn.ModeChanged()
	if step == domain.Start {
		_ = c.followKillSwitch(ctx, true)
		c.Plane.Stop() // still in the old mode
	}
	c.Plane.Use(after)
	return c.follow(ctx, step)
}
