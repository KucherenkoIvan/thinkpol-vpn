package tunnel

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func TestOnlyOverAnOpenPath(t *testing.T) {
	relay, home := netmap.NodeID{1}, netmap.NodeID{2}
	at := netip.MustParseAddr("100.64.0.2")
	var s *Paths
	up, asked := map[netmap.NodeID]bool{}, 0
	c := New(func() *Paths { return s })
	check := func(what string, peer netip.Addr, open bool) {
		t.Helper()
		before := asked
		_, err := c.Ask(t.Context(), peer, direct.Request{})
		if c.Ready(peer) != open || errors.Is(err, direct.ErrNoTunnel) == open || (asked > before) != open {
			t.Errorf("%s: ready %v, %v, asked %d times", what, c.Ready(peer), err, asked-before)
		}
	}
	check("stopped", at, false)
	s = &Paths{
		Peers:  []netmap.Peer{{ID: home, Addresses: []netip.Addr{at}, Paths: []netmap.Path{{FirstHop: home}, {FirstHop: relay}}}},
		LinkUp: func(n netmap.NodeID) bool { return up[n] },
		Ask: func(context.Context, netip.Addr, direct.Request) (direct.Answer, error) {
			asked++
			return direct.Answer{}, nil
		},
	}
	check("no link up", at, false)
	up[relay] = true
	check("by the relay", at, true)
	check("a stranger", netip.MustParseAddr("100.64.0.9"), false)
}
