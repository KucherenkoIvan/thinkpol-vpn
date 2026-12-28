package agent

import (
	"fmt"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

// MakeKeys returns the public file of the node that this machine is to be.
func (n *Newcomer) MakeKeys() ([]byte, error) {
	if !n.none.cfg.outsideSpace() { // it was given keys by hand since
		return nil, domain.ErrAlreadyInSpace
	}
	r, err := n.JoinCommands.MakeKeys()
	if err != nil {
		return nil, err
	}
	return folder.PublicFile(NodeKeys{ID: r.Node, Map: r.Map, WireGuard: r.WireGuard}), nil
}

// HandInFirstMap takes the space's public file too.
func (n *Newcomer) HandInFirstMap(trustFile, envelope []byte) (version uint64, err error) {
	if !n.none.cfg.outsideSpace() {
		return 0, domain.ErrAlreadyInSpace
	}
	trust, err := folder.ParseTrustFile(trustFile)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", domain.ErrMapRefused, err)
	}
	return n.JoinCommands.HandInFirstMap(trust, envelope)
}

// A node is in its space.

func (n *Node) MakeKeys() ([]byte, error) { return nil, n.StopJoin() }

func (n *Node) HandInFirstMap([]byte, []byte) (uint64, error) { return 0, n.StopJoin() }
