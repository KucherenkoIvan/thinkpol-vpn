package usecases

import "context"

// Rest tells the node whether the machine rests: a phone with its screen off. With resting
// it returns once every link that suspends is, so that the machine may sleep. If ctx ends
// first, or the member disconnects, the machine rests all the same, over a reconnect too.
// Without, it returns at once and ends a Rest that waits; the next packet opens the links.
//
//archcheck:ignore command-without-aggregate no rule of the connection's depends on it: it is told to the data plane alone
func (c *DeviceCommands) Rest(ctx context.Context, resting bool) error {
	var suspended <-chan struct{}
	done, err := c.take(ctx, func(context.Context) error {
		suspended = c.Plane.Rest(resting)
		return nil
	})
	if err != nil {
		return err
	}
	if err := outcome(ctx, done); err != nil || !resting {
		return err
	}
	select {
	case <-suspended:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
