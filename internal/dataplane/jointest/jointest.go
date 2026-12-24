// Package jointest is a space in memory with one server, for tests of a machine
// that joins it by a link. The server is the real [dataplane.Engine]; only the
// network under it and its TUN are stand-ins.
package jointest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/netip"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/tun/tuntest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// FastPaths are the path layer's timings, several times shorter than the
// defaults.
var FastPaths = path.Options{
	Burst:       path.Range{Min: 100 * time.Millisecond, Max: 300 * time.Millisecond},
	Response:    path.Range{Min: 100 * time.Millisecond, Max: 200 * time.Millisecond},
	IdleDefault: path.Range{Min: 500 * time.Millisecond, Max: time.Second},
	ControlHold: 400 * time.Millisecond,
	DialTimeout: time.Second,
	RedialMin:   10 * time.Millisecond,
	RedialMax:   100 * time.Millisecond,
}

// Space has one place on its server, with Link leading to it. The machine that
// dials gets Registry, whose udp is the space's network.
type Space struct {
	Link     join.Link
	Admin    netmap.NodePrivateKey
	Signing  ed25519.PrivateKey
	Registry *transport.Registry
	Server   *dataplane.Engine

	t       testing.TB
	network udpInMemory
	key     netmap.WireGuardPrivateKey
	section netmap.Section
	place   netmap.NodeID
}

type (
	wire        = memory.Network
	udpInMemory struct{ *wire }
)

func (udpInMemory) Name() string { return linksettings.UDP }

var (
	network4 = netip.MustParsePrefix("100.64.0.0/16")
	network6 = netip.MustParsePrefix("fd00:1:2::/48")
)

func NewSpace(t testing.TB, opts ...memory.Option) *Space {
	t.Helper()
	signing := ed25519.NewKeyFromSeed(random(32))
	s := &Space{
		t: t, Admin: netmap.GenerateNodeKey(), Signing: signing,
		network: udpInMemory{memory.NewNetwork(memory.Datagram, opts...)}, key: netmap.GenerateWireGuardKey(),
	}
	address := netip.MustParseAddrPort("192.0.2.1:443")
	s.section.Node = netmap.NodeSettings{
		ID: netmap.NewNodeID(), Kind: netmap.NodeServer, AllowIngress: true,
		IPv4: network4.Addr().Next(), IPv6: network6.Addr().Next(), IPv4Network: network4, IPv6Network: network6,
		Listeners: []netmap.Listener{{Transport: linksettings.UDP, Address: address}},
	}
	place := netmap.Place{
		Node: netmap.NewNodeID(), Transport: linksettings.UDP, Credential: random(linksettings.MinSecretSize),
		Until: time.Now().Add(7 * 24 * time.Hour).Truncate(time.Second),
	}
	s.section.Places, s.place = []netmap.Place{place}, place.Node
	s.Link = join.Link{
		Server: netmap.Endpoint{Transport: linksettings.UDP, Address: address, Credential: place.Credential},
		Space:  netmap.SpaceID(random(16)), SigningKey: signing.Public().(ed25519.PublicKey), Admin: s.Admin.Public(), Until: place.Until,
	}
	var err error
	if s.Registry, err = transport.NewRegistry(s.network); err != nil {
		t.Fatal(err)
	}
	s.Start()
	return s
}

func random(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// Start replaces a server that runs, whose requests are lost then, as a
// restart's are.
func (s *Space) Start() {
	s.t.Helper()
	if s.Server != nil {
		_ = s.Server.Close()
	}
	e, err := dataplane.NewEngine(dataplane.EngineConfig{
		ID: s.section.Node.ID, Space: transport.SpaceID(s.Link.Space), WireGuardKey: s.key,
		Registry: s.Registry, TUN: tuntest.NewChannelTUN().TUN(), Path: FastPaths,
	})
	if err != nil {
		s.t.Fatal(err)
	}
	s.Server = e
	s.apply()
	l, err := s.network.Listen(context.Background(), transport.ListenConfig{Address: s.Link.Server.Address.String()}, transport.Admission{Peers: e.Inbound(linksettings.UDP)})
	if err != nil {
		s.t.Fatal(err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = e.Serve(linksettings.UDP, l)
		_ = l.Close()
	}()
	s.t.Cleanup(func() { _ = e.Close(); <-served })
}

func (s *Space) apply() {
	s.t.Helper()
	if err := s.Server.Apply(context.Background(), s.section); err != nil {
		s.t.Fatal(err)
	}
}

// Request waits for the machine's request, and opens it as the admin app does.
func (s *Space) Request() join.Request {
	s.t.Helper()
	for {
		waiting, changed := s.Server.Waiting()
		sealed, ok := waiting[s.place]
		if !ok {
			select {
			case <-changed:
				continue
			case <-s.t.Context().Done():
				s.t.Fatal("nobody asked")
			}
		}
		r, err := join.OpenRequest(s.Admin, sealed[:])
		if err != nil {
			s.t.Fatal(err)
		}
		return r
	}
}

// Approve gives the server the map in which the place has become the machine.
func (s *Space) Approve(r join.Request) {
	s.t.Helper()
	p := s.section.Places[0]
	s.section.Places = nil
	s.section.Inbound = []netmap.InboundLink{{
		Peer: p.Node, PeerKind: netmap.NodeDevice, Transport: p.Transport, Credential: random(linksettings.MinSecretSize),
		Previous: &netmap.PreviousCredential{Credential: p.Credential, Until: time.Now().Add(7 * 24 * time.Hour)},
	}}
	s.section.Peers = []netmap.Peer{{
		ID: p.Node, WireGuardKey: r.WireGuardKey, Paths: []netmap.Path{{FirstHop: p.Node}},
		Addresses: []netip.Addr{s.section.Node.IPv4.Next(), s.section.Node.IPv6.Next()},
	}}
	s.apply()
}

func (s *Space) Decline() {
	s.t.Helper()
	places := []netmap.Place{s.section.Places[0]}
	places[0].Declined = true
	s.section.Places = places
	s.apply()
}

// Remove takes the place out of the server's map without a word.
func (s *Space) Remove() {
	s.t.Helper()
	s.section.Places = nil
	s.apply()
}
