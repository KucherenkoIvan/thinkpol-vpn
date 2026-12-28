package usecases

import (
	"context"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// The computer that a space begins on joins it without a link: its admin sits at it
// (docs/design/control-plane.md, "A new space"). It may be a node of another one.

// MakeKeys returns what this machine is to be a node with. Asked again it is the same. A
// join link that was under way is forgotten, as for another link.
func (c *JoinCommands) MakeKeys() (domain.JoinRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.mayBeginLocked(); err != nil {
		return domain.JoinRecord{}, err
	}
	if c.first == nil {
		first := domain.BeginSpace(domain.JoinRecord{
			Node: netmap.NewNodeID(), JoinKeys: domain.JoinKeys{Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()},
		})
		if err := c.Joins.Save(first); err != nil {
			return domain.JoinRecord{}, err
		}
		c.replaceLocked(nil)
		c.first = first
	}
	return c.first.Record(), nil
}

func (c *JoinCommands) mayBeginLocked() error {
	if err := c.asked(); err != nil {
		return err
	}
	if c.Spaces.Member == nil && (c.joinedLocked() || !c.Joins.OutsideSpace()) {
		return domain.ErrAlreadyInSpace
	}
	return nil
}

// HandInFirstMap makes this machine a node of the space that trust is of. The map has to
// have a place for the keys of MakeKeys. A node of another space has ended then, for a restart
// in this one.
func (c *JoinCommands) HandInFirstMap(ctx context.Context, trust netmap.Trust, envelope []byte) (version uint64, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.mayBeginLocked(); err != nil {
		return 0, err
	}
	if c.quit || c.restarts {
		return 0, domain.ErrNotRunning
	}
	first := c.first
	m, err := first.TakeFirstMap(trust, envelope, c.Joins.Transports(), c.Spaces.All())
	if err != nil {
		return 0, err
	}
	makeNode := func() error { return c.Joins.MakeNode(first, first.Record().Node, m) }
	if c.Spaces.Member != nil {
		return m.Header().Version, c.Spaces.Restart(ctx, func() error {
			if err := makeNode(); err != nil {
				return err
			}
			return c.Spaces.Files.Activate(trust.SpaceID)
		})
	}
	if err := makeNode(); err != nil {
		return 0, err
	}
	first.Joined()
	c.replaceLocked(first)
	return m.Header().Version, nil
}
