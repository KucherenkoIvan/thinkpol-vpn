package agent

import (
	"fmt"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// The computer that a space begins on joins it without a link: its admin sits at it
// (docs/design/control-plane.md, "A new space").

// MakeKeys returns the public file of the node that this machine is to be. Asked again it
// is the same one. A join link that was under way is forgotten, as for another link.
func (n *Newcomer) MakeKeys() ([]byte, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.none.cfg.outsideSpace() {
		return nil, ErrAlreadyInSpace
	}
	if n.first == nil {
		keys := keyfile.NewNodeKeys()
		r := domain.JoinRecord{Node: keys.ID, JoinKeys: domain.JoinKeys{Map: keys.Map, WireGuard: keys.WireGuard}}
		if err := n.none.cfg.folder().SaveJoinRecord(r); err != nil {
			return nil, err
		}
		n.replaceLocked(nil)
		n.first = &keys
	}
	return folder.PublicFile(*n.first), nil
}

// HandInFirstMap makes this machine a node of the space whose public file trustFile is. It
// has to be in the map with the keys of MakeKeys.
func (n *Newcomer) HandInFirstMap(trustFile, envelope []byte) (version uint64, err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case !n.none.cfg.outsideSpace():
		return 0, ErrAlreadyInSpace
	case n.quit:
		return 0, ErrNotRunning
	case n.first == nil:
		return 0, fmt.Errorf("%w: this machine made no keys for it", ErrMapRefused)
	}
	trust, err := folder.ParseTrustFile(trustFile)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrMapRefused, err)
	}
	m, section, err := openMap(envelope, trust, *n.first)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrMapRefused, err)
	}
	if !domain.Fits(false, section) {
		return 0, fmt.Errorf("%w: it asks this machine to serve", ErrMapRefused)
	}
	if t := n.transports(); t != nil && !slices.ContainsFunc(section.Links, func(l netmap.Link) bool {
		return slices.ContainsFunc(l.Endpoints, func(e netmap.Endpoint) bool { return slices.Contains(t, e.Transport) })
	}) {
		return 0, ErrConfigDiffers
	}
	r := JoinRequest{LAN: section.Node.LAN, Tunnel: section.Node.Tunnel, KillSwitch: true}
	if err := n.becomeNode(r, *n.first, m); err != nil {
		return 0, err
	}
	n.replaceLocked(domain.JoinedFirst())
	return m.Header().Version, nil
}

// A node is in its space.

func (n *Node) MakeKeys() ([]byte, error) { return nil, n.StopJoin() }

func (n *Node) HandInFirstMap([]byte, []byte) (uint64, error) { return 0, n.StopJoin() }
