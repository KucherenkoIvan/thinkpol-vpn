package domain_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// What is dialed of a map whose relay 1 has reality on two ports, udp, and xhttp as a
// fallback, and whose relay 2 has udp. Peer 3 is behind both, 4 behind relay 2 alone.
func TestWhatIsDialedIsWhatTheMemberChose(t *testing.T) {
	first, second := netmap.NodeID{1}, netmap.NodeID{2}
	peer := func(id byte, hops ...netmap.NodeID) netmap.Peer {
		p := netmap.Peer{ID: netmap.NodeID{id}}
		for _, h := range hops {
			p.Paths = append(p.Paths, netmap.Path{FirstHop: h})
		}
		return p
	}
	section := netmap.Section{
		Links: []netmap.Link{
			{Peer: first, Endpoints: []netmap.Endpoint{{Transport: "reality", LinkMTU: 1}, {Transport: "udp"}, {Transport: "reality", LinkMTU: 2}, {Transport: "xhttp", FallbackOnly: true}}},
			{Peer: second, Endpoints: []netmap.Endpoint{{Transport: "udp"}}},
		},
		Peers: []netmap.Peer{peer(1, first), peer(2, second), peer(3, first, second), peer(4, second)},
	}
	const (
		allOfFirst  = "1: reality1 udp0 reality2 xhttp0"
		allOfSecond = "2: udp0"
		allPeers    = "1<1 2<2 3<1,2 4<2"
	)
	onlySecond := section
	onlySecond.Links = section.Links[1:]
	noEndpoint := section
	noEndpoint.Links = []netmap.Link{{Peer: first}, section.Links[1]}
	// Relay 2 alone, and device 5.
	withDevice := section
	withDevice.Links = []netmap.Link{section.Links[1], {Peer: netmap.NodeID{5}, Endpoints: []netmap.Endpoint{{Transport: "p2p"}, {Transport: "udp"}}}}
	phone := peer(5, netmap.NodeID{5}, second)
	phone.Sleeps = true
	withDevice.Peers = []netmap.Peer{phone}
	order := func(names ...string) domain.TransportChoice { return domain.TransportChoice{Order: names} }
	off := domain.TransportChoice{Off: true}
	for _, c := range []struct {
		name    string
		section netmap.Section
		choices domain.TransportChoices
		links   []string
		peers   string
	}{
		{"nothing chosen", section, nil, []string{allOfFirst, allOfSecond}, allPeers},
		{"the member's order, and no others", section, domain.TransportChoices{first: order("udp", "reality")}, []string{"1: udp0 reality1 reality2", allOfSecond}, allPeers},
		{"one the map has no more", section, domain.TransportChoices{first: order("tls", "udp")}, []string{"1: udp0", allOfSecond}, allPeers},
		{"none the map has", section, domain.TransportChoices{first: order("tls")}, []string{allOfFirst, allOfSecond}, allPeers},
		{"a fallback now", section, domain.TransportChoices{first: order("xhttp")}, []string{allOfFirst, allOfSecond}, allPeers},
		{"off", section, domain.TransportChoices{second: off}, []string{allOfFirst}, "1<1 2< 3<1 4<"},
		{"all off", section, domain.TransportChoices{first: off, second: off}, []string{allOfFirst, allOfSecond}, allPeers},
		{"the only one the map has is off", onlySecond, domain.TransportChoices{first: order("udp"), second: off}, []string{allOfSecond}, allPeers},
		{"off, and the other has nothing to dial", noEndpoint, domain.TransportChoices{second: off}, []string{"1:", allOfSecond}, allPeers},
		{"off, and another device is no relay", withDevice, domain.TransportChoices{second: off}, []string{allOfSecond, "5: p2p0 udp0"}, "5<5,2"},
		{"nor is it picked for", withDevice, domain.TransportChoices{{5}: order("udp"), first: off}, []string{allOfSecond, "5: p2p0 udp0"}, "5<5,2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := fmt.Sprint(c.section)
			got := c.choices.Dialed(c.section)
			var links, peers []string
			for _, l := range got.Links {
				text := fmt.Sprintf("%d:", l.Peer[0])
				for _, e := range l.Endpoints {
					text += fmt.Sprintf(" %s%d", e.Transport, e.LinkMTU)
				}
				links = append(links, text)
			}
			for _, p := range got.Peers {
				var hops []string
				for _, h := range p.Paths {
					hops = append(hops, fmt.Sprint(h.FirstHop[0]))
				}
				peers = append(peers, fmt.Sprintf("%d<%s", p.ID[0], strings.Join(hops, ",")))
			}
			if !slices.Equal(links, c.links) || strings.Join(peers, " ") != c.peers {
				t.Errorf("dials %q to reach %q, want %q and %q", links, peers, c.links, c.peers)
			}
			if fmt.Sprint(c.section) != before {
				t.Error("the map's section changed")
			}
		})
	}
}
