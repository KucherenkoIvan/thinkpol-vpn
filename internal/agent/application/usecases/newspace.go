package usecases

import (
	"context"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// The computer that a space begins on joins it without a link: its admin sits at it
// (docs/design/control-plane.md, "A new space"). It may be a node of another one.

// MakeKeys returns what this machine is to be a node with. Asked again it is the same. A
// join link that was under way is forgotten, as for another link; a space the machine is in
// goes on.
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
	if err := c.askedLocked(); err != nil {
		return err
	}
	if c.joinedLocked() || c.Member == nil && !c.Joins.OutsideSpace() {
		return domain.ErrAlreadyInSpace
	}
	return nil
}

// HandInFirstMap makes this machine a node of the space that trust is of. The map has to
// have a place for the keys of MakeKeys. On a node of another space it returns once that has
// ended, for Begin.
func (c *JoinCommands) HandInFirstMap(ctx context.Context, trust netmap.Trust, envelope []byte) (version uint64, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.mayBeginLocked(); err != nil {
		return 0, err
	}
	if c.quit {
		return 0, domain.ErrNotRunning
	}
	first := c.first
	m, err := first.TakeFirstMap(trust, envelope, c.Joins.Transports(), c.In())
	if err != nil {
		return 0, err
	}
	if c.Member != nil {
		if err := c.leaveLocked(ctx); err != nil {
			return 0, err
		}
		c.firstMap = m
		return m.Header().Version, nil
	}
	if err := c.Joins.MakeNode(first, first.Record().Node, m); err != nil {
		return 0, err
	}
	first.Joined()
	c.replaceLocked(first)
	return m.Header().Version, nil
}

// Begin makes the machine a node of the space whose first map was handed in while it was one of
// another, if it was, once that space's files wait among the others.
func (c *JoinCommands) Begin() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.firstMap == nil {
		return nil
	}
	return c.Joins.MakeNode(c.first, c.first.Record().Node, c.firstMap)
}
