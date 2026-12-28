package usecases

import (
	"context"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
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
	if _, err := c.store(func() (domain.Choices, error) { return domain.Choices{KillSwitch: new(false)}, nil }); err != nil {
		return err
	}
	done, err := c.takeDown(context.WithoutCancel(ctx), c.quit)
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

func (c *DeviceCommands) quit(ctx context.Context) error {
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
	if left := c.Host.Leave(); len(left) > 0 {
		return &domain.HostNotRestoredError{Left: left}
	}
	err = c.Conn.Quit()
	c.refused(err)
	return err
}
