package usecases

import (
	"context"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Quit turns the kill switch off, disconnects and ends the node with nothing of it left on
// the host. It returns once the node has ended, or why it runs on. It goes on without its
// caller.
//
// A kill switch that can't be removed fails it before the tunnel goes, which would leave
// the machine blocked. A node that ends meanwhile for another reason
// (domain.ErrNotRunning) comes back disconnected, the kill switch off.
func (c *DeviceCommands) Quit(ctx context.Context) error {
	if err := c.Member.Asked(); err != nil {
		return err
	}
	return c.end(ctx, func() error {
		err := c.Conn.Quit()
		c.refused(err)
		return err
	})
}

// Leave is a Quit that takes the machine out of its space before the node ends.
func (c *DeviceCommands) Leave(ctx context.Context) error {
	if err := c.Member.Asked(); err != nil {
		return err
	}
	if c.Space == nil {
		return domain.ErrFilesElsewhere
	}
	return c.end(ctx, func() error {
		if err := c.Space.Leave(); err != nil {
			return err
		}
		err := c.Conn.Leave()
		c.refused(err)
		return err
	})
}

// GoOnIn ends the node for the service to go on in another space, zero for none. It returns
// once the node has ended. That is a stop: the kill switch holds, and another space that
// connects does so as this one was connected.
func (c *DeviceCommands) GoOnIn(ctx context.Context, space netmap.SpaceID) error {
	done, err := c.take(ctx, func(context.Context) error {
		// What this space's default turned on, the machine would forget. In mode lan it
		// wasn't applied.
		if k := c.KillSwitchSettings(); k.On && !k.ModeLAN {
			if _, err := c.store(func() (domain.Choices, error) { return domain.Choices{KillSwitch: new(true)}, nil }); err != nil {
				return err
			}
		}
		c.Conn.GoOnIn(space)
		return nil
	})
	if err != nil {
		return err
	}
	if err := <-done; err != nil {
		return err
	}
	c.Turns.Ended()
	return nil
}

// end has last come once nothing of the node is on the host.
func (c *DeviceCommands) end(ctx context.Context, last func() error) error {
	if _, err := c.store(func() (domain.Choices, error) { return domain.Choices{KillSwitch: new(false)}, nil }); err != nil {
		return err
	}
	done, err := c.takeDown(context.WithoutCancel(ctx), func(ctx context.Context) error {
		if err := c.vacate(ctx); err != nil {
			return err
		}
		return last()
	})
	if err != nil {
		return err
	}
	if err := <-done; err != nil {
		c.record(func() bool { return c.taken })
		return err
	}
	c.Turns.Ended()
	return nil
}

func (c *DeviceCommands) vacate(ctx context.Context) error {
	err := c.KillSwitch.Remove()
	if err != nil {
		err = &domain.KillSwitchNotEnforcedError{Reason: domain.KillSwitchRemoveFailed}
	} else {
		err = c.disconnect(ctx)
	}
	_ = c.settle(ctx, false)
	if err != nil {
		return err
	}
	if left := c.Host.Clean(); len(left) > 0 {
		return &domain.HostNotRestoredError{Left: left}
	}
	return nil
}
