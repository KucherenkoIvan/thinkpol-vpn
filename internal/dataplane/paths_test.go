package dataplane_test

import (
	"bytes"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func nid(b byte) netmap.NodeID { return netmap.NodeID{b} }

func pid(b byte) path.NodeID { return path.NodeID{b} }

// Of the two ends of a fastest path the device picks and the server follows.
func TestTheDevicePicksTheFastestPath(t *testing.T) {
	for kind, want := range map[netmap.NodeKind]path.Peer{netmap.NodeDevice: {Fastest: true}, netmap.NodeServer: {Follow: true}} {
		c := dataplane.PathConfigFrom(netmap.Section{
			Node:    netmap.NodeSettings{ID: nid(1), Kind: kind, AllowIngress: true},
			Inbound: []netmap.InboundLink{{Peer: nid(2), PeerKind: netmap.NodeServer}},
			Peers:   []netmap.Peer{{ID: nid(3), Paths: []netmap.Path{{FirstHop: nid(2)}}, Fastest: true}},
			Routes:  []netmap.Route{{Destination: nid(3), NextHops: []netmap.NodeID{nid(2)}, Follow: true}},
		}, nil, false)
		if len(c.Peers) != 1 || c.Peers[0].Fastest != want.Fastest || c.Peers[0].Follow != want.Follow {
			t.Errorf("%v: peers %+v, want %+v", kind, c.Peers, want)
		}
		if len(c.Table.Routes) != 1 || !c.Table.Routes[0].Follow {
			t.Errorf("%v: routes %+v, want one that follows", kind, c.Table.Routes)
		}
	}
}

func TestLinksToWhatSleepsAreOnDemand(t *testing.T) {
	reg, err := transport.NewRegistry(udp.New(udp.Options{}))
	if err != nil {
		t.Fatal(err)
	}
	eps := []netmap.Endpoint{{Transport: "udp", Address: netip.MustParseAddrPort("192.0.2.1:4500"), Credential: bytes.Repeat([]byte{7}, udp.MinSecretSize)}}
	c := dataplane.PathConfigFrom(netmap.Section{
		Node:  netmap.NodeSettings{ID: nid(1), Kind: netmap.NodeDevice},
		Links: []netmap.Link{{Peer: nid(2), Endpoints: eps}, {Peer: nid(3), Endpoints: eps}, {Peer: nid(4), Endpoints: eps}},
		Peers: []netmap.Peer{{ID: nid(2)}, {ID: nid(3), Sleeps: true}},
	}, reg, false)
	got := map[path.NodeID]bool{}
	for _, l := range c.Table.Links {
		got[l.Node] = l.OnDemand
	}
	if want := map[path.NodeID]bool{pid(2): false, pid(3): true, pid(4): false}; !maps.Equal(got, want) {
		t.Errorf("on demand: %v, want %v", got, want)
	}
}

// A section as the map's reader may hand it over: well formed, but with
// everything only the map builder would have refused.
func TestPathConfigSkipsWhatItCannotUse(t *testing.T) {
	reg, err := transport.NewRegistry(udp.New(udp.Options{}))
	if err != nil {
		t.Fatal(err)
	}
	secret := bytes.Repeat([]byte{7}, udp.MinSecretSize)
	good := netmap.Endpoint{Transport: "udp", Address: netip.MustParseAddrPort("192.0.2.1:4500"), Credential: secret}
	with := func(f func(*netmap.Endpoint)) netmap.Endpoint { e := good; f(&e); return e }
	buckets := transport.Shaping{Padding: transporttest.Buckets(256, 1280)}
	encoded, err := buckets.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	shaped := with(func(e *netmap.Endpoint) { e.Shaping = encoded })

	const self, relay, entry, device, stranger, nowhere = 1, 2, 3, 4, 5, 6
	s := netmap.Section{
		Node: netmap.NodeSettings{ID: nid(self)},
		Links: []netmap.Link{
			{Peer: nid(relay), Endpoints: []netmap.Endpoint{
				with(func(e *netmap.Endpoint) { e.Transport = "carrier-pigeon" }),
				with(func(e *netmap.Endpoint) { e.Address = netip.AddrPort{} }),
				with(func(e *netmap.Endpoint) { e.Address = netip.MustParseAddrPort("0.0.0.0:4500") }),
				with(func(e *netmap.Endpoint) { e.Credential = []byte("short") }),
				with(func(e *netmap.Endpoint) { e.Shaping = []byte{0xff, 0xff} }),
				shaped,
			}},
			{Peer: nid(nowhere), Endpoints: []netmap.Endpoint{with(func(e *netmap.Endpoint) { e.Transport = "tls" })}},
			{Peer: nid(self), Endpoints: []netmap.Endpoint{good}},
		},
		Inbound: []netmap.InboundLink{{Peer: nid(entry)}, {Peer: nid(device)}},
		Routes: []netmap.Route{
			{Destination: nid(device), NextHops: []netmap.NodeID{nid(stranger), nid(device)}},
			{Destination: nid(stranger), NextHops: []netmap.NodeID{nid(stranger), nid(self)}},
			{Destination: nid(self), NextHops: []netmap.NodeID{nid(relay)}},
			{Destination: nid(nowhere)},
		},
		Peers: []netmap.Peer{
			{ID: nid(device), Paths: []netmap.Path{{FirstHop: nid(nowhere)}, {FirstHop: nid(relay)}, {FirstHop: nid(entry)}}},
			{ID: nid(stranger), Paths: []netmap.Path{{FirstHop: nid(stranger)}}},
			{ID: nid(self), Paths: []netmap.Path{{FirstHop: nid(relay)}}},
		},
	}
	c := dataplane.PathConfigFrom(s, reg, false)

	if len(c.Table.Links) != 1 || c.Table.Links[0].Node != pid(relay) || len(c.Table.Links[0].Endpoints) != 1 {
		t.Fatalf("links %+v, want the relay with its one good endpoint", c.Table.Links)
	}
	if ep := c.Table.Links[0].Endpoints[0]; ep.Address != "192.0.2.1:4500" || ep.Transport != "udp" || !bytes.Equal(ep.Config.Credential, secret) || ep.Dialer == nil || ep.Config.Shaping != buckets {
		t.Fatalf("endpoint %+v", ep)
	}
	want := []path.Route{{Destination: pid(device), NextHops: []path.NodeID{pid(device)}}}
	if !slices.EqualFunc(c.Table.Routes, want, func(a, b path.Route) bool {
		return a.Destination == b.Destination && slices.Equal(a.NextHops, b.NextHops)
	}) {
		t.Fatalf("routes %+v, want %+v", c.Table.Routes, want)
	}
	if len(c.Peers) != 2 ||
		c.Peers[0].ID != pid(device) || !slices.Equal(c.Peers[0].FirstHops, []path.NodeID{pid(relay), pid(entry)}) ||
		c.Peers[1].ID != pid(stranger) || len(c.Peers[1].FirstHops) != 0 {
		t.Fatalf("peers %+v, want the device through the relay and the entry, and the stranger with no path", c.Peers)
	}
	var details strings.Builder
	got := make(map[dataplane.Skip]bool)
	for _, d := range c.Skipped {
		details.WriteString(d.Error() + "\n")
		got[d.Skip] = true
	}
	for _, want := range []dataplane.Skip{
		{Node: nid(relay), What: dataplane.ItemEndpoint, Reason: dataplane.ReasonUnknownTransport},
		{Node: nid(relay), What: dataplane.ItemEndpoint, Reason: dataplane.ReasonUnusableAddress},
		{Node: nid(relay), What: dataplane.ItemEndpoint, Reason: dataplane.ReasonRefused},
		{Node: nid(relay), What: dataplane.ItemEndpoint, Reason: dataplane.ReasonBadShaping},
		{Node: nid(nowhere), What: dataplane.ItemLink, Reason: dataplane.ReasonNoEndpoint},
		{Node: nid(self), What: dataplane.ItemLink, Reason: dataplane.ReasonNotANode},
		{Node: nid(device), What: dataplane.ItemHop, Reason: dataplane.ReasonNotAdjacent},
		{Node: nid(stranger), What: dataplane.ItemRoute, Reason: dataplane.ReasonNoNextHop},
		{Node: nid(self), What: dataplane.ItemRoute, Reason: dataplane.ReasonNotANode},
		{Node: nid(stranger), What: dataplane.ItemPeer, Reason: dataplane.ReasonNoPath},
		{Node: nid(self), What: dataplane.ItemPeer, Reason: dataplane.ReasonNotANode},
	} {
		if !got[want] {
			t.Errorf("no skip %v among:\n%s", want, details.String())
		}
	}
	// The details quote the map; the skips never do.
	if !strings.Contains(details.String(), "carrier-pigeon") {
		t.Errorf("details don't say which transport:\n%s", details.String())
	}
	for s := range got {
		if strings.Contains(s.String(), "192.0.2") || strings.Contains(s.String(), "carrier-pigeon") {
			t.Errorf("skip %q quotes the map", s)
		}
	}
}

// An endpoint by the egress interface is one more way in the link's order: used where the
// server has the interface, and skipped, saying so, where it has none. A program would
// dial it by the uplink.
func TestAnEndpointByTheEgressInterface(t *testing.T) {
	reg, err := transport.NewRegistry(udp.New(udp.Options{}), program.New("pigeon"))
	if err != nil {
		t.Fatal(err)
	}
	secret := bytes.Repeat([]byte{7}, udp.MinSecretSize)
	at := func(address, name string, byExit bool) netmap.Endpoint {
		return netmap.Endpoint{Transport: name, Address: netip.MustParseAddrPort(address), Credential: secret, ByEgressInterface: byExit}
	}
	s := netmap.Section{
		Node: netmap.NodeSettings{ID: nid(1), Kind: netmap.NodeServer},
		Links: []netmap.Link{{Peer: nid(2), Endpoints: []netmap.Endpoint{
			at("192.0.2.1:7000", "pigeon", true), at("192.0.2.1:4500", "udp", true), at("192.0.2.1:4501", "udp", false),
		}}},
	}
	for egressInterface, want := range map[bool][]string{true: {"192.0.2.1:4500", "192.0.2.1:4501"}, false: {"192.0.2.1:4501"}} {
		c := dataplane.PathConfigFrom(s, reg, egressInterface)
		var got []string
		for _, e := range c.Table.Links[0].Endpoints {
			got = append(got, e.Address)
			if e.ByEgressInterface != (e.Address == "192.0.2.1:4500") {
				t.Errorf("%s by the egress interface: %v", e.Address, e.ByEgressInterface)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("egress interface %v: endpoints %v, want %v", egressInterface, got, want)
		}
		if len(c.Skipped) != 3-len(want) {
			t.Errorf("egress interface %v: skipped %v", egressInterface, c.Skipped)
		}
		for _, d := range c.Skipped {
			if d.Skip != (dataplane.Skip{Node: nid(2), What: dataplane.ItemEndpoint, Reason: dataplane.ReasonNoEgressInterface}) {
				t.Errorf("skipped %v", d.Skip)
			}
		}
	}
}
