// Package tunnel is direct's courier by the overlay: the question goes to the far end
// over a path through the space's servers that is up already.
package tunnel

import (
	"context"
	"net/netip"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Paths are what a running data plane has.
type Paths struct {
	Peers  []netmap.Peer
	LinkUp func(neighbour netmap.NodeID) bool
	// Ask sends the question into the overlay.
	Ask func(ctx context.Context, peer netip.Addr, r direct.Request) (direct.Answer, error)
}

// Up is whether a path to p begins with a link that is up.
func (s Paths) Up(p netmap.Peer) bool {
	return slices.ContainsFunc(p.Paths, func(h netmap.Path) bool { return s.LinkUp(h.FirstHop) })
}

type courier struct{ now func() *Paths }

// New's now is nil while there is no data plane.
func New(now func() *Paths) direct.Courier { return courier{now} }

func (c courier) Ready(peer netip.Addr) bool {
	s := c.now()
	return s != nil && slices.ContainsFunc(s.Peers, func(p netmap.Peer) bool { return slices.Contains(p.Addresses, peer) && s.Up(p) })
}

func (c courier) Ask(ctx context.Context, peer netip.Addr, r direct.Request) (direct.Answer, error) {
	s := c.now()
	if s == nil || !c.Ready(peer) {
		return direct.Answer{}, direct.ErrNoTunnel
	}
	return s.Ask(ctx, peer, r)
}
