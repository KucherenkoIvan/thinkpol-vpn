package netmap_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net/netip"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// A space of two nodes: a laptop connects to a server, and they reach each other. The admin
// builds the map, and the laptop reads its section.
func Example() {
	recoveryKey, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		log.Fatal(err)
	}
	_, signingKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		log.Fatal(err)
	}
	secret := make([]byte, 32) // the link's
	_, _ = rand.Read(secret)
	laptopKey, serverKey := netmap.GenerateNodeKey(), netmap.GenerateNodeKey()

	node := func(address string, s netmap.Switches) netmap.NodeSettings {
		return netmap.NodeSettings{
			ID: netmap.NewNodeID(), Switches: s,
			IPv4: netip.MustParseAddr("100.64.0." + address), IPv4Network: netip.MustParsePrefix("100.64.0.0/24"),
			IPv6: netip.MustParseAddr("fd00:1:2::" + address), IPv6Network: netip.MustParsePrefix("fd00:1:2::/48"),
		}
	}
	laptop := node("2", netmap.Switches{LAN: true})
	server := node("1", netmap.Switches{LAN: true, Ingress: true})
	listen := netip.MustParseAddrPort("192.0.2.1:51820")
	server.Listeners = []netmap.Listener{{Transport: "udp", Address: listen}}
	// Each is the other's peer, over the one link between them.
	peer := func(n netmap.NodeSettings) netmap.Peer {
		return netmap.Peer{
			ID: n.ID, WireGuardKey: netmap.GenerateWireGuardKey().Public(), // made on the node in life
			Addresses: []netip.Addr{n.IPv4, n.IPv6}, Paths: []netmap.Path{{FirstHop: n.ID}},
		}
	}

	contents := netmap.Contents{
		SpaceID: netmap.NewSpaceID(), Version: 1, RecoveryKey: recoveryKey,
		Recipients: []netmap.Recipient{
			{Key: laptopKey.Public(), Section: netmap.Section{
				Node: laptop, Peers: []netmap.Peer{peer(server)},
				Links: []netmap.Link{{Peer: server.ID, Endpoints: []netmap.Endpoint{{Transport: "udp", Address: listen, Credential: secret}}}},
			}},
			{Key: serverKey.Public(), Section: netmap.Section{
				Node: server, Peers: []netmap.Peer{peer(laptop)},
				Inbound: []netmap.InboundLink{{Peer: laptop.ID, Transport: "udp", Credential: secret}},
			}},
		},
	}
	first, err := netmap.Build(signingKey, contents)
	if err != nil {
		log.Fatal(err)
	}

	// The laptop knows the space's keys and has its own.
	trust := netmap.Trust{SpaceID: contents.SpaceID, SigningKey: signingKey.Public().(ed25519.PublicKey), RecoveryKey: recoveryKey}
	current, err := netmap.Verify(first, trust)
	if err != nil {
		log.Fatal(err)
	}
	section, err := current.Open(laptopKey)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(section.Node.IPv4, "connects to", section.Links[0].Endpoints[0].Address)

	// Another map comes, from anybody. The laptop takes a newer one alone.
	contents.Version = 2
	second, err := netmap.Build(signingKey, contents)
	if err != nil {
		log.Fatal(err)
	}
	if current, err = current.Next(second); err != nil {
		log.Fatal(err)
	}
	fmt.Println("version", current.Header().Version, bytes.Equal(current.Bytes(), second))
	_, err = current.Next(first)
	fmt.Println(errors.Is(err, netmap.ErrNotNewer))
	// Output:
	// 100.64.0.2 connects to 192.0.2.1:51820
	// version 2 true
	// true
}

func ExampleParseRule() {
	r, err := netmap.ParseRule("geoip:nl -> direct")
	fmt.Println(r.Match.Kind, r.Match.Value, r.Action == netmap.Direct, err)

	_, err = netmap.ParseRule("cidr:192.0.2.1/24 -> block")
	fmt.Println(err)
	// Output:
	// geoip nl true <nil>
	// matcher "cidr:192.0.2.1/24": prefix 192.0.2.1/24 has host bits set
}
