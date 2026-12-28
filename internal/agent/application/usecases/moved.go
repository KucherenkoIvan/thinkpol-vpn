package usecases

import "context"

// Moved tells the node that the machine is on another network than before, or on none
// (online false): what it has open belongs to the old one.
//
//archcheck:ignore command-without-aggregate no rule of the connection's depends on it: it is told to the data plane alone
func (c *DeviceCommands) Moved(ctx context.Context, online bool) error {
	done, err := c.take(ctx, func(context.Context) error {
		c.Plane.Moved(online)
		return nil
	})
	if err != nil {
		return err
	}
	return outcome(ctx, done)
}
