package dataplane_test

import (
	"bytes"
	"net/netip"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	transportv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/transport/v1"
)

// The kill switch, a server for its worker and the routes let these out: what no link
// dials isn't among them.
func TestDialedEndpoints(t *testing.T) {
	reg, err := transport.NewRegistry(udp.New(udp.Options{}), reality.New(reality.Options{}), p2p.New(p2p.Options{}), program.New("pigeon"))
	if err != nil {
		t.Fatal(err)
	}
	settings, err := proto.Marshal(&transportv1.RealityDialSettings{ServerName: "www.example.net", PublicKey: bytes.Repeat([]byte{9}, linksettings.KeySize)})
	if err != nil {
		t.Fatal(err)
	}
	secret := bytes.Repeat([]byte{7}, udp.MinSecretSize)
	at := netip.MustParseAddrPort
	byUDP := func(a netip.AddrPort) netmap.Endpoint {
		return netmap.Endpoint{Transport: "udp", Address: a, Credential: secret}
	}
	change := func(f func(*netmap.Endpoint)) netmap.Endpoint {
		e := byUDP(at("192.0.2.9:4500"))
		f(&e)
		return e
	}
	home := dataplane.DialedEndpoint{Address: at("192.0.2.1:4500"), Network: "udp"}
	byExit := change(func(e *netmap.Endpoint) { e.ByExitInterface = true })

	for name, c := range map[string]struct {
		endpoints     []netmap.Endpoint
		exitInterface bool
		want          []dataplane.DialedEndpoint
	}{
		"udp":                   {endpoints: []netmap.Endpoint{byUDP(home.Address)}, want: []dataplane.DialedEndpoint{home}},
		"listed twice":          {endpoints: []netmap.Endpoint{byUDP(home.Address), byUDP(home.Address)}, want: []dataplane.DialedEndpoint{home}},
		"in IPv6 form":          {endpoints: []netmap.Endpoint{byUDP(at("[::ffff:192.0.2.1]:4500"))}, want: []dataplane.DialedEndpoint{home}},
		"IPv6":                  {endpoints: []netmap.Endpoint{byUDP(at("[2001:db8::1]:4500"))}, want: []dataplane.DialedEndpoint{{Address: at("[2001:db8::1]:4500"), Network: "udp"}}},
		"reality":               {endpoints: []netmap.Endpoint{{Transport: "reality", Address: at("192.0.2.1:443"), Credential: make([]byte, linksettings.ShortIDSize), Settings: settings}}, want: []dataplane.DialedEndpoint{{Address: at("192.0.2.1:443"), Network: "tcp"}}},
		"by the exit interface": {endpoints: []netmap.Endpoint{byExit}, exitInterface: true, want: []dataplane.DialedEndpoint{{Address: byExit.Address, Network: "udp", ByExitInterface: true}}},

		"by an exit interface that isn't there": {endpoints: []netmap.Endpoint{byExit}},
		"a plugin's":                            {endpoints: []netmap.Endpoint{change(func(e *netmap.Endpoint) { e.Transport = "pigeon" })}},
		"p2p, without an address":               {endpoints: []netmap.Endpoint{{Transport: "p2p", Credential: secret, Settings: linksettings.P2PSettings(netip.MustParseAddr("10.213.77.2"))}}},
		"an unknown transport":                  {endpoints: []netmap.Endpoint{change(func(e *netmap.Endpoint) { e.Transport = "raven" })}},
		"no port":                               {endpoints: []netmap.Endpoint{byUDP(at("192.0.2.9:0"))}},
		"no address":                            {endpoints: []netmap.Endpoint{byUDP(netip.AddrPort{})}},
		"nobody's address":                      {endpoints: []netmap.Endpoint{byUDP(at("0.0.0.0:4500"))}},
		"a credential that can't be right":      {endpoints: []netmap.Endpoint{change(func(e *netmap.Endpoint) { e.Credential = nil })}},
		"an MTU too small for the overlay":      {endpoints: []netmap.Endpoint{change(func(e *netmap.Endpoint) { e.LinkMTU = dataplane.MinLinkMTU - 1 })}},
	} {
		s := netmap.Section{Node: netmap.NodeSettings{ID: nid(1)}, Links: []netmap.Link{{Peer: nid(2), Endpoints: c.endpoints}}}
		if got := dataplane.DialedEndpoints(s, reg, c.exitInterface); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}

	// Each link of the node's has its own, but one to itself.
	s := netmap.Section{Node: netmap.NodeSettings{ID: nid(1)}, Links: []netmap.Link{
		{Peer: nid(2), Endpoints: []netmap.Endpoint{byUDP(home.Address)}},
		{Peer: nid(3), Endpoints: []netmap.Endpoint{byUDP(at("192.0.2.3:4500"))}},
		{Peer: nid(1), Endpoints: []netmap.Endpoint{byUDP(at("192.0.2.4:4500"))}},
	}}
	if got, want := dataplane.DialedEndpoints(s, reg, false), []dataplane.DialedEndpoint{home, {Address: at("192.0.2.3:4500"), Network: "udp"}}; !slices.Equal(got, want) {
		t.Errorf("of three links: %v, want %v", got, want)
	}
}
