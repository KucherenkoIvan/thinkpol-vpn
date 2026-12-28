package dataplane_test

import (
	"bytes"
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

// Of the two ends of a fastest path one picks, and the other and the relays follow.
func TestTheMapSaysWhoPicksTheFastestPath(t *testing.T) {
	hop := []netmap.Path{{FirstHop: nid(2)}}
	c := dataplane.PathConfigFrom(netmap.Section{
		Node:    netmap.NodeSettings{ID: nid(1)},
		Inbound: []netmap.InboundLink{{Peer: nid(2), WithoutIngress: true}},
		Peers:   []netmap.Peer{{ID: nid(3), Paths: hop, Fastest: true}, {ID: nid(4), Paths: hop, Follow: true}},
		Routes:  []netmap.Route{{Destination: nid(3), NextHops: []netmap.NodeID{nid(2)}, Follow: true}},
	}, nil, false)
	if len(c.Peers) != 2 || !c.Peers[0].Fastest || c.Peers[0].Follow || c.Peers[1].Fastest || !c.Peers[1].Follow {
		t.Errorf("peers %+v", c.Peers)
	}
	if len(c.Table.Routes) != 1 || !c.Table.Routes[0].Follow {
		t.Errorf("routes %+v, want one that follows", c.Table.Routes)
	}
}

// What the map says of a link goes ahead of what its ends do, but never between two nodes
// that others get through.
func TestWhichLinksSuspend(t *testing.T) {
	yes, no := new(true), new(false)
	for name, tc := range map[string]struct {
		link                    *bool
		idle, sleeps, closedOff bool
		on                      netmap.Switches
		want                    bool
	}{
		"nobody says so":                           {want: false},
		"the node does":                            {idle: true, want: true},
		"the far end sleeps":                       {sleeps: true, want: true},
		"a node with ingress does":                 {idle: true, on: netmap.Switches{Ingress: true}, want: false},
		"a relay does":                             {idle: true, on: netmap.Switches{Relay: true}, want: false},
		"an exit node does":                        {idle: true, on: netmap.Switches{Egress: true}, want: false},
		"one that runs closed off does":            {idle: true, closedOff: true, want: false},
		"the link does, the node doesn't":          {link: yes, want: true},
		"the node does, the link doesn't":          {link: no, idle: true, want: false},
		"a link on demand doesn't":                 {link: no, sleeps: true, want: false},
		"a link between two servers does":          {link: yes, closedOff: true, want: false},
		"a link between two homes with ingress":    {link: yes, on: netmap.Switches{Ingress: true}, want: false},
		"a link of a home with ingress to a phone": {link: yes, sleeps: true, on: netmap.Switches{Ingress: true}, want: true},
	} {
		s := netmap.Section{Node: netmap.NodeSettings{ID: nid(1), Switches: tc.on}, Peers: []netmap.Peer{{ID: nid(2), Sleeps: tc.sleeps}, {ID: nid(3), Sleeps: !tc.sleeps}}}
		if got := dataplane.Suspends(s, netmap.Link{Peer: nid(2), Suspend: tc.link}, tc.idle, tc.closedOff); got != tc.want {
			t.Errorf("%s: suspends %v", name, got)
		}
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
		Node: netmap.NodeSettings{ID: nid(self), Switches: netmap.Switches{Ingress: true}},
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
		Node: netmap.NodeSettings{ID: nid(1)},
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
