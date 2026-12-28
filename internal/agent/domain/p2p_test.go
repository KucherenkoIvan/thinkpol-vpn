package domain_test

import (
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// A link by p2p alone that is down is no problem only where the peer has another path.
func TestALinkThatMayNotOpenIsNoProblemBesideAnotherPath(t *testing.T) {
	home, relay := netmap.NodeID{1}, netmap.NodeID{2}
	for name, tc := range map[string]struct {
		transport string
		paths     []netmap.Path
		want      []netmap.NodeID
	}{
		"through a relay too": {linksettings.P2P, []netmap.Path{{FirstHop: home}, {FirstHop: relay}}, []netmap.NodeID{home}},
		"the only path":       {linksettings.P2P, []netmap.Path{{FirstHop: home}}, nil},
		"over udp":            {"udp", []netmap.Path{{FirstHop: home}, {FirstHop: relay}}, nil},
	} {
		got := domain.SpareNeighbors(netmap.Section{Peers: []netmap.Peer{{ID: home, Paths: tc.paths}},
			Links: []netmap.Link{{Peer: home, Endpoints: []netmap.Endpoint{{Transport: tc.transport}}}}})
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
