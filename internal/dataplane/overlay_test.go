package dataplane_test

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func udpRegistry(t *testing.T) *transport.Registry {
	t.Helper()
	reg, err := transport.NewRegistry(udp.New(udp.Options{}))
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestOverlayMTU(t *testing.T) {
	reg := udpRegistry(t)
	secret := bytes.Repeat([]byte{7}, udp.MinSecretSize)
	shaped, err := transport.Shaping{Padding: transporttest.Buckets(512, 1200, 1600)}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	section := func(dialShaping, acceptShaping []byte) netmap.Section {
		return netmap.Section{
			Node: netmap.NodeSettings{ID: nid(1), Switches: netmap.Switches{Ingress: true}},
			Links: []netmap.Link{{Peer: nid(2), Endpoints: []netmap.Endpoint{{
				Transport: "udp", Address: netip.MustParseAddrPort("192.0.2.2:4500"), Credential: secret, Shaping: dialShaping,
			}}}},
			Inbound: []netmap.InboundLink{{Peer: nid(3), Transport: "udp", Credential: secret, Shaping: acceptShaping}},
		}
	}
	// nodeMTU is the node's own cap on what its udp links send (0: none).
	mtu := func(s netmap.Section, nodeMTU int) int {
		u := udp.New(udp.Options{})
		if err := u.Configure(fmt.Appendf(nil, `{"max_send_mtu": %d}`, nodeMTU)); err != nil {
			t.Fatal(err)
		}
		reg, err := transport.NewRegistry(u)
		if err != nil {
			t.Fatal(err)
		}
		pc, in := dataplane.PathConfigFrom(s, reg, false), dataplane.InboundFrom(s, reg, transport.SpaceID{9})
		return dataplane.OverlayMTU(&pc, &in, reg)
	}
	// udp's default network MTU, 1460 − 48 − 74 (udp) − 26 (path) − 32:
	// IPv6's minimum.
	if got := mtu(section(nil, nil), 0); got != 1280 {
		t.Fatalf("unshaped udp on its default: %d, want 1280", got)
	}
	// The node's own setting is a cap: it lowers the default, never raises it.
	for node, want := range map[int]int{1450: 1270, 1500: 1280} {
		if got := mtu(section(nil, nil), node); got != want {
			t.Fatalf("unshaped udp, the node's %d: %d, want %d", node, got, want)
		}
	}
	// Buckets cap what a link carries at the largest bucket that fits
	// (1200), on either end of the node's links.
	for name, s := range map[string]netmap.Section{"dialed": section(shaped, nil), "accepted": section(nil, shaped)} {
		if got, want := mtu(s, 0), 1200-74-26-32; got != want {
			t.Fatalf("%s link shaped: %d, want %d", name, got, want)
		}
	}
	if got := mtu(netmap.Section{Node: netmap.NodeSettings{ID: nid(1)}}, 0); got != 1280 {
		t.Fatalf("no links: %d, want udp's 1280", got)
	}

	// The map's MTU for a link, dialed or accepted, replaces the default,
	// and the node's own caps it.
	fromMap := func(dialed, accepted uint32) netmap.Section {
		s := section(nil, nil)
		s.Links[0].Endpoints[0].LinkMTU, s.Inbound[0].LinkMTU = dialed, accepted
		return s
	}
	for _, c := range []struct {
		name             string
		dialed, accepted uint32
		node, want       int
	}{
		{"dialed link 1400", 1400, 0, 0, 1220},
		{"accepted link 1400", 0, 1400, 0, 1220},
		{"both links 1500", 1500, 1500, 0, 1320},
		{"jumbo links, as much as the path layer carries", 9000, 9000, 0, path.MaxMessageSize - 32},
		{"node 1450 below the map's 1500", 1500, 1500, 1450, 1270},
		{"map 1400 below the node's 1450", 1400, 1500, 1450, 1220},
	} {
		if got := mtu(fromMap(c.dialed, c.accepted), c.node); got != c.want {
			t.Fatalf("%s: %d, want %d", c.name, got, c.want)
		}
	}

	// A link that leaves less than the minimum is dropped, not the section.
	tiny, err := transport.Shaping{Padding: transporttest.Buckets(400, 8000)}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]netmap.Section{"dialed": section(tiny, nil), "accepted": section(nil, tiny)} {
		pc, in := dataplane.PathConfigFrom(s, reg, false), dataplane.InboundFrom(s, reg, transport.SpaceID{9})
		if got := dataplane.OverlayMTU(&pc, &in, reg); got != 1280 {
			t.Fatalf("%s link too small: MTU %d, want the other link's 1280", name, got)
		}
		skipped := append(pc.Skipped, in.Skipped...)
		if len(pc.Table.Links)+len(in.Links["udp"]) != 1 || len(skipped) == 0 || skipped[0].Reason != dataplane.ReasonMTUTooSmall {
			t.Fatalf("%s link too small: links %d + %d, skipped %v", name, len(pc.Table.Links), len(in.Links["udp"]), skipped)
		}
	}
}

// A node starts at the budget of its links' first endpoints: a fallback
// endpoint with a smaller one lowers the overlay only once its link is up
// (the engine's rule), and LinkBudgets has each endpoint's for that.
func TestOverlayMTUStartsFromTheFirstEndpoints(t *testing.T) {
	reg, err := transport.NewRegistry(udp.New(udp.Options{}), memory.NewNetwork(memory.Datagram))
	if err != nil {
		t.Fatal(err)
	}
	secret := bytes.Repeat([]byte{7}, udp.MinSecretSize)
	s := netmap.Section{
		Node: netmap.NodeSettings{ID: nid(1)},
		Links: []netmap.Link{{Peer: nid(2), Endpoints: []netmap.Endpoint{
			{Transport: memory.Name, Address: netip.MustParseAddrPort("192.0.2.2:443"), Credential: []byte("m")},
			{Transport: "udp", Address: netip.MustParseAddrPort("192.0.2.2:4500"), Credential: secret},
		}}},
	}
	pc, in := dataplane.PathConfigFrom(s, reg, false), dataplane.InboundFrom(s, reg, transport.SpaceID{9})
	b := dataplane.LinkBudgetsOf(&pc, &in, reg)
	// memory adds nothing: 1500 − 48 − 26 − 32.
	if want := []int{1394, 1280}; b.Initial() != 1394 || !slices.Equal(b.Dialed[path.NodeID(nid(2))], want) {
		t.Fatalf("initial %d, endpoints %v; want 1394 and %v", b.Initial(), b.Dialed[path.NodeID(nid(2))], want)
	}
}

// Only links that carry traffic set the overlay MTU: a link just dialed
// (a return to a udp endpoint that a censor keeps killing, say) is up but
// not active, and never lowers it; once traffic moves to it, it does. An
// accepted link counts the same way.
func TestALinkOnProbationDoesNotLowerTheOverlayMTU(t *testing.T) {
	reg, err := transport.NewRegistry(udp.New(udp.Options{}), memory.NewNetwork(memory.Datagram))
	if err != nil {
		t.Fatal(err)
	}
	secret := bytes.Repeat([]byte{7}, udp.MinSecretSize)
	s := netmap.Section{
		Node: netmap.NodeSettings{ID: nid(1), Switches: netmap.Switches{Ingress: true}},
		Links: []netmap.Link{{Peer: nid(2), Endpoints: []netmap.Endpoint{
			{Transport: "udp", Address: netip.MustParseAddrPort("192.0.2.2:4500"), Credential: secret},
			{Transport: memory.Name, Address: netip.MustParseAddrPort("192.0.2.2:443"), Credential: []byte("m")},
		}}},
		Inbound: []netmap.InboundLink{
			{Peer: nid(3), Transport: "udp", Credential: secret},
			{Peer: nid(3), Transport: memory.Name, Credential: []byte("m")},
		},
	}
	pc, in := dataplane.PathConfigFrom(s, reg, false), dataplane.InboundFrom(s, reg, transport.SpaceID{9})
	b := dataplane.LinkBudgetsOf(&pc, &in, reg)
	neighbors := func(dialedActive, acceptedActive string) []path.NeighborStatus {
		return []path.NeighborStatus{
			{Node: path.NodeID(nid(2)), State: path.Up, Links: []path.LinkStatus{
				{Dialed: true, Transport: "udp", Endpoint: 0, Up: true, Active: dialedActive == "udp"},
				{Dialed: true, Transport: memory.Name, Endpoint: 1, Up: true, Active: dialedActive == memory.Name},
			}},
			{Node: path.NodeID(nid(3)), State: path.Up, Links: []path.LinkStatus{
				{Transport: "udp", Endpoint: -1, Up: true, Active: acceptedActive == "udp"},
				{Transport: memory.Name, Endpoint: -1, Up: true, Active: acceptedActive == memory.Name},
			}},
		}
	}
	for _, c := range []struct {
		name             string
		dialed, accepted string
		want             int
	}{
		{"both on the fallback, udp just dialed", memory.Name, memory.Name, 1394},
		{"the dialed link moved to udp", "udp", memory.Name, 1280},
		{"the accepted link moved to udp", memory.Name, "udp", 1280},
	} {
		if got, ok := b.UpMTU(neighbors(c.dialed, c.accepted)); !ok || got != c.want {
			t.Errorf("%s: %d (%v), want %d", c.name, got, ok, c.want)
		}
	}
	if _, ok := b.UpMTU(neighbors("", "")); ok {
		t.Error("no link carries traffic, yet an MTU")
	}

	s.Node.MaxOverlayMTU = 1300
	_, limited := dataplane.AcceptedInbound(s, reg, transport.SpaceID{9})
	for active, want := range map[string]int{memory.Name: 1300, "udp": 1280} {
		if got, ok := limited.UpMTU(neighbors("", active)); !ok || got != want {
			t.Errorf("the map's limit is 1300 and %s carries traffic: %d (%v), want %d", active, got, ok, want)
		}
	}
}

// The map's link MTU is the path MTU of datagram
// transports: it lowers a udp link's budget, never a stream transport's,
// whose packets TCP segments to fit (reality's stays 1500 − 130).
func TestALinkMTUBindsDatagramTransportsOnly(t *testing.T) {
	reg, err := transport.NewRegistry(udp.New(udp.Options{}), reality.New(reality.Options{}))
	if err != nil {
		t.Fatal(err)
	}
	b := dataplane.LinkBudgetsOf(&dataplane.PathConfig{}, &dataplane.InboundConfig{}, reg)
	want, _ := b.Budget("reality", transport.Shaping{}, 0)
	if m, _ := b.Budget("reality", transport.Shaping{}, 1300); m != want {
		t.Errorf("reality under a link MTU of 1300: %d for the overlay, want %d as without one", m, want)
	}
	if m, _ := b.Budget("udp", transport.Shaping{}, 1300); m != 1300-180 {
		t.Errorf("udp under a link MTU of 1300: %d for the overlay, want %d", m, 1300-180)
	}
}

// MinLinkMTU is the smallest link MTU that leaves MinOverlayMTU on an
// unshaped link of every built-in transport, and udp, the one with the
// most overhead, has no byte to spare at it.
func TestMinLinkMTU(t *testing.T) {
	reg, err := transport.NewRegistry(udp.New(udp.Options{}), reality.New(reality.Options{}))
	if err != nil {
		t.Fatal(err)
	}
	b := dataplane.LinkBudgetsOf(&dataplane.PathConfig{}, &dataplane.InboundConfig{}, reg)
	for _, name := range reg.Names() {
		if m, _ := b.Budget(name, transport.Shaping{}, dataplane.MinLinkMTU); m < dataplane.MinOverlayMTU {
			t.Errorf("%s on %d: %d for the overlay, want at least %d", name, dataplane.MinLinkMTU, m, dataplane.MinOverlayMTU)
		}
	}
	if m, _ := b.Budget("udp", transport.Shaping{}, dataplane.MinLinkMTU-1); m >= dataplane.MinOverlayMTU {
		t.Errorf("udp on %d: %d for the overlay, want less than %d", dataplane.MinLinkMTU-1, m, dataplane.MinOverlayMTU)
	}
}

// A map builder budgets links with linksettings' numbers, the engine with the
// transports themselves.
func TestTheBuildersBudgetIsTheEngines(t *testing.T) {
	for _, tr := range []transport.Transport{udp.New(udp.Options{}), reality.New(reality.Options{})} {
		for _, mtu := range []int{0, dataplane.MinLinkMTU, 1300, 1500, 8313, 8314, 8315, 65535} {
			if got, want := linksettings.OverlayMTU(tr.Name(), mtu), dataplane.OverlayBudget(tr, transport.Shaping{}, mtu); got != want {
				t.Errorf("%s on %d: the builder leaves the overlay %d, the engine %d", tr.Name(), mtu, got, want)
			}
		}
	}
}

// AcceptedInbound is what a listener accepts, the engine's and the
// supervisor's alike: the space stamped, and links too small for the
// overlay left out as the engine leaves them out.
func TestAcceptedInbound(t *testing.T) {
	reg := udpRegistry(t)
	tiny, err := transport.Shaping{Padding: transporttest.Buckets(400, 8000)}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	secret := func(b byte) []byte { return bytes.Repeat([]byte{b}, udp.MinSecretSize) }
	s := netmap.Section{
		Node: netmap.NodeSettings{ID: nid(1), Switches: netmap.Switches{Ingress: true}},
		Inbound: []netmap.InboundLink{
			{Peer: nid(2), Transport: "udp", Credential: secret(2)},
			{Peer: nid(3), Transport: "udp", Credential: secret(3), Shaping: tiny},
		},
	}
	in, b := dataplane.AcceptedInbound(s, reg, transport.SpaceID{9})
	s.Node.MaxOverlayMTU = 1200
	if _, capped := dataplane.AcceptedInbound(s, reg, transport.SpaceID{9}); b.Initial() != 1280 || capped.Initial() != 1200 {
		t.Fatalf("starts at %d, and at %d with the map's limit of 1200; want 1280 and 1200", b.Initial(), capped.Initial())
	}
	if m, ok := b.Accepted["udp"][path.NodeID(nid(2))]; !ok || m != 1280 || len(b.Accepted["udp"]) != 1 {
		t.Fatalf("budgets %v, want 1280 for the link kept alone", b.Accepted)
	}
	if len(in.Links["udp"]) != 1 || in.Links["udp"][0].Peer != (transport.Identity{Space: transport.SpaceID{9}, Node: transport.NodeID(nid(2))}) {
		t.Fatalf("accepted %+v", in.Links)
	}
	if len(in.Skipped) != 1 || in.Skipped[0].Reason != dataplane.ReasonMTUTooSmall {
		t.Fatalf("skipped %v", in.Skipped)
	}
}

func overlaySection() netmap.Section {
	return netmap.Section{Node: netmap.NodeSettings{
		ID:          nid(1),
		IPv4:        netip.MustParseAddr("100.64.0.1"),
		IPv6:        netip.MustParseAddr("fd00:1:2::1"),
		IPv4Network: netip.MustParsePrefix("100.64.0.0/16"),
		IPv6Network: netip.MustParsePrefix("fd00:1:2::/48"),
	}}
}

func addrs(ss ...string) []netip.Addr {
	var out []netip.Addr
	for _, s := range ss {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

// A section as the map's reader may hand it over: peers the map builder
// would have refused are left out, so WireGuard never holds two peers
// with one allowed IP.
func TestOverlayConfigSkipsPeersItCannotConfigureSafely(t *testing.T) {
	own := netmap.GenerateWireGuardKey().Public()
	key := func() netmap.WireGuardKey { return netmap.GenerateWireGuardKey().Public() }
	shared := key()
	s := overlaySection()
	s.Peers = []netmap.Peer{
		{ID: nid(2), WireGuardKey: key(), Addresses: addrs("100.64.0.2", "fd00:1:2::2")},                    // fine
		{ID: nid(3), WireGuardKey: key(), Addresses: addrs("100.64.0.3", "100.64.0.33")},                    // fine, two IPv4s
		{ID: nid(4), WireGuardKey: key(), Addresses: addrs("100.64.0.4", "100.64.0.5")},                     // collides with 5
		{ID: nid(5), WireGuardKey: key(), Addresses: addrs("100.64.0.5")},                                   // collides with 4
		{ID: nid(6), WireGuardKey: shared, Addresses: addrs("100.64.0.6")},                                  // key shared with 7
		{ID: nid(7), WireGuardKey: shared, Addresses: addrs("100.64.0.7")},                                  // key shared with 6
		{ID: nid(8), WireGuardKey: own, Addresses: addrs("100.64.0.8")},                                     // the node's key
		{ID: nid(9), Addresses: addrs("100.64.0.9")},                                                        // zero key
		{ID: nid(10), WireGuardKey: key(), Addresses: addrs("100.64.0.1")},                                  // the node's address
		{ID: nid(11), WireGuardKey: key(), Addresses: addrs("100.65.0.11")},                                 // outside
		{ID: nid(12), WireGuardKey: key(), Addresses: addrs("fd00:9::12")},                                  // outside
		{ID: nid(13), WireGuardKey: key(), Addresses: addrs("::ffff:100.64.0.13")},                          // mapped: outside
		{ID: nid(14), WireGuardKey: key()},                                                                  // no address
		{ID: nid(1), WireGuardKey: key(), Addresses: addrs("100.64.0.15")},                                  // the node itself
		{ID: nid(16), WireGuardKey: key(), Addresses: []netip.Addr{{}, netip.MustParseAddr("100.64.0.16")}}, // invalid address
	}
	c, err := dataplane.OverlayConfigFrom(s, own, 1328)
	if err != nil {
		t.Fatal(err)
	}
	var ids []byte
	for _, p := range c.Peers {
		ids = append(ids, p.ID[0])
	}
	if !slices.Equal(ids, []byte{2, 3}) {
		t.Fatalf("peers %v, want 2 and 3", ids)
	}
	want := map[byte]dataplane.Reason{
		4: dataplane.ReasonAddressClaimed, 5: dataplane.ReasonAddressClaimed,
		6: dataplane.ReasonKeyClaimed, 7: dataplane.ReasonKeyClaimed,
		8: dataplane.ReasonOwnKey, 9: dataplane.ReasonZeroKey, 10: dataplane.ReasonOwnAddress,
		11: dataplane.ReasonOutsideOverlay, 12: dataplane.ReasonOutsideOverlay, 13: dataplane.ReasonOutsideOverlay,
		14: dataplane.ReasonNoAddress, 1: dataplane.ReasonNotANode, 16: dataplane.ReasonOutsideOverlay,
	}
	if len(c.Skipped) != len(want) {
		t.Fatalf("skipped %d, want %d: %v", len(c.Skipped), len(want), c.Skipped)
	}
	for _, d := range c.Skipped {
		if d.What != dataplane.ItemPeer || want[d.Node[0]] != d.Reason {
			t.Errorf("skip %v, want %v for peer %d", d.Skip, want[d.Node[0]], d.Node[0])
		}
	}
	if c.IPv6Off != nil || len(c.Addrs) != 2 || c.Addrs[0] != netip.MustParsePrefix("100.64.0.1/16") || c.Addrs[1] != netip.MustParsePrefix("fd00:1:2::1/48") {
		t.Fatalf("addresses %v, IPv6 off: %v", c.Addrs, c.IPv6Off)
	}
	if !slices.Equal(c.Networks, []netip.Prefix{netip.MustParsePrefix("100.64.0.0/16"), netip.MustParsePrefix("fd00:1:2::/48")}) {
		t.Fatalf("networks %v", c.Networks)
	}
	if !slices.Equal(c.Local, addrs("100.64.0.1", "fd00:1:2::1")) {
		t.Fatalf("local %v", c.Local)
	}
}

func TestOverlayConfigTurnsIPv6Off(t *testing.T) {
	own := netmap.GenerateWireGuardKey().Public()
	s := overlaySection()
	s.Peers = []netmap.Peer{
		{ID: nid(2), WireGuardKey: netmap.GenerateWireGuardKey().Public(), Addresses: addrs("100.64.0.2", "fd00:1:2::2")},
		{ID: nid(3), WireGuardKey: netmap.GenerateWireGuardKey().Public(), Addresses: addrs("fd00:1:2::3")},
	}
	check := func(name string, s netmap.Section, mtu int, why error) {
		t.Helper()
		c, err := dataplane.OverlayConfigFrom(s, own, mtu)
		if err != nil {
			t.Fatal(err)
		}
		if !errors.Is(c.IPv6Off, why) {
			t.Fatalf("%s: IPv6 off: %v, want %v", name, c.IPv6Off, why)
		}
		if len(c.Addrs) != 1 || len(c.Local) != 1 || len(c.Peers) != 1 || !slices.Equal(c.Peers[0].Addresses, addrs("100.64.0.2")) {
			t.Fatalf("%s: %+v, want IPv4 only, without the IPv6-only peer", name, c)
		}
		// The router still decides the IPv6 network by peers: none.
		if len(c.Networks) != 2 {
			t.Fatalf("%s: networks %v, want both, carried or not", name, c.Networks)
		}
	}
	check("small MTU", s, 1279, dataplane.ErrIPv6MTU)
	noV6 := s
	noV6.Node.IPv6 = netip.Addr{}
	check("no address", noV6, 1328, dataplane.ErrNoIPv6Address)
	outside := s
	outside.Node.IPv6 = netip.MustParseAddr("fd00:9::1")
	check("address outside", outside, 1328, dataplane.ErrNoIPv6Address)
}

func TestOverlayConfigRefusesWhatItCannotRunWith(t *testing.T) {
	own := netmap.GenerateWireGuardKey().Public()
	if _, err := dataplane.OverlayConfigFrom(overlaySection(), own, dataplane.MinOverlayMTU-1); !errors.Is(err, dataplane.ErrMTUTooSmall) {
		t.Fatalf("MTU below the minimum: %v", err)
	}
	for name, change := range map[string]func(*netmap.NodeSettings){
		"no IPv4":         func(n *netmap.NodeSettings) { n.IPv4 = netip.Addr{} },
		"IPv4 outside":    func(n *netmap.NodeSettings) { n.IPv4 = netip.MustParseAddr("100.65.0.1") },
		"no IPv4 network": func(n *netmap.NodeSettings) { n.IPv4Network = netip.Prefix{} },
		"IPv6 as IPv4":    func(n *netmap.NodeSettings) { n.IPv4, n.IPv4Network = n.IPv6, n.IPv6Network },
	} {
		s := overlaySection()
		change(&s.Node)
		if _, err := dataplane.OverlayConfigFrom(s, own, 1328); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestInboundFromStampsTheSpaceAndSkipsWhatItCannotUse(t *testing.T) {
	reg, err := transport.NewRegistry(udp.New(udp.Options{}), memory.NewNetwork(memory.Datagram))
	if err != nil {
		t.Fatal(err)
	}
	secret := bytes.Repeat([]byte{7}, udp.MinSecretSize)
	space := transport.SpaceID{9}
	s := netmap.Section{
		Node: netmap.NodeSettings{ID: nid(1), Switches: netmap.Switches{Ingress: true}},
		Inbound: []netmap.InboundLink{
			{Peer: nid(2), Transport: "udp", Credential: secret},
			{Peer: nid(3), Transport: memory.Name, Credential: []byte("m")},
			{Peer: nid(4), Transport: "carrier-pigeon", Credential: secret},
			{Peer: nid(5), Transport: "udp", Credential: []byte("short")},
			{Peer: nid(6), Transport: "udp", Credential: secret, Shaping: []byte{0xff, 0xff}},
			{Peer: nid(1), Transport: "udp", Credential: secret},
		},
	}
	c := dataplane.InboundFrom(s, reg, space)
	if len(c.Links["udp"]) != 1 || len(c.Links[memory.Name]) != 1 || len(c.Skipped) != 4 {
		t.Fatalf("links %v, skipped %v", c.Links, c.Skipped)
	}
	if pl := c.Links["udp"][0]; pl.Peer != (transport.Identity{Space: space, Node: transport.NodeID(nid(2))}) || !bytes.Equal(pl.Verifier, secret) {
		t.Fatalf("udp link %+v", pl)
	}
}

// With ingress off, the one inbound table keeps only the links that need none, and
// a node whose link is refused is no first hop or next hop there either.
func TestAcceptedInboundHonoursIngress(t *testing.T) {
	reg := udpRegistry(t)
	secret := func(b byte) []byte { return bytes.Repeat([]byte{b}, udp.MinSecretSize) }
	s := netmap.Section{
		Node: netmap.NodeSettings{ID: nid(1)},
		Inbound: []netmap.InboundLink{
			{Peer: nid(2), WithoutIngress: true, Transport: "udp", Credential: secret(2)},
			{Peer: nid(3), Transport: "udp", Credential: secret(3)},
		},
		Routes: []netmap.Route{{Destination: nid(3), NextHops: []netmap.NodeID{nid(3)}}},
	}
	accepted := func() []transport.NodeID {
		var ids []transport.NodeID
		in, _ := dataplane.AcceptedInbound(s, reg, transport.SpaceID{9})
		for _, l := range in.Links["udp"] {
			ids = append(ids, l.Peer.Node)
		}
		return ids
	}

	if got := accepted(); !slices.Equal(got, []transport.NodeID{transport.NodeID(nid(2))}) {
		t.Fatalf("ingress off accepts %v, want only the link that needs none", got)
	}
	in, _ := dataplane.AcceptedInbound(s, reg, transport.SpaceID{9})
	if len(in.Skipped) != 1 || in.Skipped[0].Reason != dataplane.ReasonIngressOff {
		t.Fatalf("skipped %v", in.Skipped)
	}
	if pc := dataplane.PathConfigFrom(s, reg, false); len(pc.Table.Routes) != 0 {
		t.Fatalf("routes through a refused node: %+v", pc.Table.Routes)
	}

	s.Node.Ingress = true
	if got := accepted(); len(got) != 2 {
		t.Fatalf("ingress on accepts %v, want both", got)
	}
	if pc := dataplane.PathConfigFrom(s, reg, false); len(pc.Table.Routes) != 1 {
		t.Fatalf("routes %+v, want the one to the device", pc.Table.Routes)
	}
}

// Why IPv6 is off is a code, whatever wraps the reason; a reason without
// one of its own is "other", never empty.
func TestIPv6OffIsACode(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want dataplane.IPv6Off
	}{
		{fmt.Errorf("overlay: %w", dataplane.ErrIPv6MTU), dataplane.IPv6OffMTU},
		{dataplane.ErrNoIPv6Address, dataplane.IPv6OffNoAddress},
		{errors.New("a reason without a code"), dataplane.IPv6OffOther},
	} {
		if got := dataplane.IPv6OffCodeForTest(tc.err); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.err, got, tc.want)
		}
	}
}
