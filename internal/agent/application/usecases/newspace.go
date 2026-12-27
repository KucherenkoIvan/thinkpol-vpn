package usecases

import (
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// The computer that a space begins on joins it without a link: its admin sits at it
// (docs/design/control-plane.md, "A new space").

// MakeKeys returns what this machine is to be a node with. Asked again it is the same. A
// join link that was under way is forgotten, as for another link.
func (c *JoinCommands) MakeKeys() (domain.JoinRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.joinedLocked() {
		return domain.JoinRecord{}, domain.ErrAlreadyInSpace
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

// HandInFirstMap makes this machine a node of the space that trust is of. The map has to
// have a place for the keys of MakeKeys.
func (c *JoinCommands) HandInFirstMap(trust netmap.Trust, envelope []byte) (version uint64, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.joinedLocked():
		return 0, domain.ErrAlreadyInSpace
	case c.quit:
		return 0, ports.ErrNotRunning
	}
	first := c.first
	m, err := first.TakeFirstMap(trust, envelope, c.Joins.Transports())
	if err != nil {
		return 0, err
	}
	if err := c.Joins.MakeNode(first, first.Record().Node, m); err != nil {
		return 0, err
	}
	first.Joined()
	c.replaceLocked(first)
	return m.Header().Version, nil
}
