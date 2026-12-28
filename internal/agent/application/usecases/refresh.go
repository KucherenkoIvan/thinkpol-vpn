package usecases

import (
	"context"
	"errors"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

// refreshWithin is for the node's turn and the links together.
const refreshWithin = 10 * time.Second

// Refresh asks how every link is now, and returns once that is known, or as much of it as
// is after refreshWithin. With no links to ask, disconnected or in no space, it does nothing.
func (c *DeviceCommands) Refresh(ctx context.Context) error {
	if err := c.Member.Asked(); err != nil {
		if errors.Is(err, domain.ErrNoSpace) {
			return nil
		}
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, refreshWithin)
	defer cancel()
	var known <-chan struct{}
	done, err := c.take(ctx, func(context.Context) error {
		known = c.Plane.Refresh()
		return nil
	})
	if err == nil {
		err = outcome(ctx, done)
	}
	if err == nil {
		select {
		case <-known:
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	return err
}
