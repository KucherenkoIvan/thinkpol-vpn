package usecases

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// SpaceCommands is a device's spaces, of which it runs one or none. Any goroutine may call it.
type SpaceCommands struct {
	// Member is nil in no space, and Active zero.
	Member *domain.Membership
	Active domain.Space
	// ActiveName is what its map calls it now.
	ActiveName func() string
	// Files is nil where the service wouldn't go on from them.
	Files ports.SpacesRepository
	// Restart writes and ends what runs, for the service to go on from the files. LeaveActive
	// has it go on in no space.
	Restart     func(ctx context.Context, write func() error) error
	LeaveActive func(ctx context.Context) error

	mu     sync.Mutex
	others domain.Spaces
}

// Resume takes the spaces that aren't active as the files have them.
func (c *SpaceCommands) Resume(others domain.Spaces) { c.others = others }

// Others are the spaces that aren't active.
func (c *SpaceCommands) Others() domain.Spaces {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.others)
}

// All has the active one too.
func (c *SpaceCommands) All() domain.Spaces {
	if c.Member == nil {
		return c.Others()
	}
	active := c.Active
	active.Name = c.ActiveName()
	return append(c.Others(), active)
}

func (c *SpaceCommands) asked() error {
	if c.Member != nil && c.Member.Asked() != nil {
		return c.Member.Asked()
	}
	if c.Files == nil {
		return domain.ErrFilesElsewhere
	}
	return nil
}

// Activate returns once what ran has ended. The service then goes on in that space.
func (c *SpaceCommands) Activate(ctx context.Context, id netmap.SpaceID) error {
	if err := c.asked(); err != nil {
		return err
	}
	s := c.All().Find(id)
	switch {
	case s == nil:
		return domain.ErrUnknownSpace
	case s.Active:
		return nil
	case s.Unreadable:
		return domain.ErrSpaceUnreadable
	}
	err := c.Restart(ctx, func() error { return c.Files.Activate(id) })
	if errors.Is(err, domain.ErrSpaceUnreadable) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if s := c.others.Find(id); s != nil {
			*s = domain.Space{ID: id, Unreadable: true}
		}
	}
	return err
}

// Leave takes the machine out of a space. Nothing stops for another
// one, whose files are gone when it returns.
func (c *SpaceCommands) Leave(ctx context.Context, id netmap.SpaceID) error {
	if c.Member != nil && id == c.Active.ID {
		return c.LeaveActive(ctx)
	}
	if err := c.asked(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.others.Find(id)
	if s == nil {
		return domain.ErrUnknownSpace
	}
	if err := c.Files.LeaveOther(id); err != nil {
		s.Unreadable = true // some of it is gone
		return err
	}
	c.others = slices.DeleteFunc(slices.Clone(c.others), func(o domain.Space) bool { return o.ID == id })
	return nil
}
