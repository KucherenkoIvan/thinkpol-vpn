package usecases

import (
	"context"
	"errors"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

// Restore decides whether the node connects as it starts: as this boot's record says, else
// as the choices do, and without a record kept as byHand does. first is whether the boot
// has no record yet, for the caller to RecordTaken once the node runs. It must be called under
// the host lock, which `thinkpol rollback` records the boot's choice under: a start reads
// the record after a rollback's, or runs before the rollback can take the lock.
func (c *DeviceCommands) Restore(byHand bool) (first bool) {
	connect := byHand
	if c.Record != nil {
		onBoot := c.Settings().ConnectOnBoot
		last, recorded, err := c.Record.Load()
		switch {
		case err != nil:
			c.Log.Warn("the connect choice of this boot can't be read: starting as connect-on-boot says", "connect_on_boot", onBoot, "err", err)
		case recorded:
			c.Log.Info("starting as recorded in this boot", "connect", last)
		}
		first = err != nil || !recorded
		connect = onBoot
		if !first {
			connect = domain.StartsConnected(&last, onBoot)
		}
	}
	c.Conn, c.taken = domain.NewConnection(connect, c.Member.Out()), connect
	return first
}

// Connect returns once the data plane is up, or why it failed to start. A device removed
// from its space comes up once a map includes it again.
func (c *DeviceCommands) Connect(ctx context.Context) error {
	if c.Member.ClosedOff() {
		return domain.ErrClosedOff
	}
	done, err := c.Turns.Take(ctx, func(ctx context.Context) error {
		c.record(func() bool { c.taken = true; return true })
		err := c.connect(ctx)
		_ = c.settle(ctx, false)
		return err
	})
	if err != nil {
		return err
	}
	return outcome(ctx, done)
}

func (c *DeviceCommands) connect(ctx context.Context) error {
	step, err := c.Conn.Connect(c.Member.Out())
	c.refused(err)
	if err == nil {
		err = c.follow(ctx, step)
	}
	if err != nil {
		return err
	}
	switch c.Conn.State() {
	case domain.ConnectionRemoved:
		c.Log.Info("connecting once a map has a section that this node runs")
	case domain.ConnectionRunning:
		return c.Plane.Unprotected()
	}
	return nil
}

// Disconnect returns once the data plane is down. The choice is recorded before the node
// hears of it, so a node that can't act on it (busy with a first start that fails:
// ports.ErrNotRunning) starts disconnected next time. A caller whose ctx ends first
// while the node still runs puts the node's own choice back in the record.
func (c *DeviceCommands) Disconnect(ctx context.Context) error {
	if c.Member.ClosedOff() {
		return domain.ErrClosedOff
	}
	done, err := c.takeDown(ctx, func(ctx context.Context) error {
		err := c.disconnect(ctx)
		_ = c.settle(ctx, false)
		return err
	})
	if err != nil {
		return err
	}
	return outcome(ctx, done)
}

func (c *DeviceCommands) takeDown(ctx context.Context, do func(context.Context) error) (<-chan error, error) {
	c.record(func() bool { return false })
	done, err := c.Turns.Take(ctx, do)
	if err != nil && !errors.Is(err, ports.ErrNotRunning) {
		c.record(func() bool { return c.taken })
	}
	return done, err
}

func (c *DeviceCommands) disconnect(ctx context.Context) error {
	c.record(func() bool { c.taken = false; return false })
	step, err := c.Conn.Disconnect()
	c.refused(err)
	if err != nil {
		return err
	}
	return c.follow(ctx, step)
}

// outcome lets the caller go when its ctx ends; the node goes on.
func outcome(ctx context.Context, done <-chan error) error {
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
