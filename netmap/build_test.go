package netmap

import (
	"bytes"
	"errors"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/shaping"
)

// TestBuildRejectsInvalidContents covers Build's policy and consistency
// checks; readers don't repeat them (TestOpenChecksOnlyWellFormedness).
func TestBuildRejectsInvalidContents(t *testing.T) {
	// Recipients: 0 entry, 1 exit, 2 and 3 devices (see newFixture).
	f := newFixture(t, 2, 2)
	type mutation func(c *Contents)
	section := func(i int, m func(s *Section)) mutation {
		return func(c *Contents) {
			recipients := append([]Recipient(nil), c.Recipients...)
			s := recipients[i].Section
			s.Node.Listeners = append([]Listener(nil), s.Node.Listeners...)
			s.Peers = append([]Peer(nil), s.Peers...)
			s.Links = append([]Link(nil), s.Links...)
			s.Inbound = append([]InboundLink(nil), s.Inbound...)
			s.Places = append([]Place(nil), s.Places...)
			s.Routes = append([]Route(nil), s.Routes...)
			s.Blobs = append([]BlobRef(nil), s.Blobs...)
			s.Rules = append([]Rule(nil), s.Rules...)
			s.Chains = append([]Chain(nil), s.Chains...)
			m(&s)
			recipients[i].Section = s
			c.Recipients = recipients
		}
	}
	entry := func(m func(s *Section)) mutation { return section(0, m) }
	exit := func(m func(s *Section)) mutation { return section(1, m) }
	device := func(m func(s *Section)) mutation { return section(2, m) }
	entryID := f.contents.Recipients[0].Section.Node.ID
	exitID := f.contents.Recipients[1].Section.Node.ID
	deviceID := f.contents.Recipients[2].Section.Node.ID
	exitDialed := f.contents.Recipients[0].Section.Links[0].Endpoints[0].Address // the entry dials the exit there
	lowOrder := mustKey(t, "e0eb7a7c3b41b8ae1656e3faf19fc46ada098deb9c32b1fd866205165f49b800")

	relay := func(mutate func(r *NostrRelay)) func(*Contents) {
		return device(func(s *Section) {
			s.Outside.NostrRelays = slices.Clone(s.Outside.NostrRelays)
			mutate(&s.Outside.NostrRelays[0])
		})
	}
	stun := func(servers ...string) func(*Contents) {
		return device(func(s *Section) {
			s.Outside.STUN = nil
			for _, a := range servers {
				s.Outside.STUN = append(s.Outside.STUN, netip.MustParseAddrPort(a))
			}
		})
	}
	tests := []struct {
		name   string
		mutate mutation
	}{
		// header
		{"zero space id", func(c *Contents) { c.SpaceID = SpaceID{} }},
		{"zero version", func(c *Contents) { c.Version = 0 }},
		{"version above 2^53", func(c *Contents) { c.Version = MaxVersion + 1 }},
		{"no recovery key", func(c *Contents) { c.RecoveryKey = nil }},
		{"recovery key is the signing key", func(c *Contents) { c.RecoveryKey = f.signingPublic() }},
		{"zero blob hash", func(c *Contents) { c.Blobs = []BlobRef{{Kind: BlobGeoIP, Size: 1}} }},
		{"blob of size 0", func(c *Contents) { c.Blobs = []BlobRef{{Kind: BlobGeoIP, SHA256: [32]byte{9}}} }},
		{"blob of unknown kind", func(c *Contents) { c.Blobs = []BlobRef{{Kind: 9, SHA256: [32]byte{9}, Size: 1}} }},
		{"blob named in the header", func(c *Contents) { c.Blobs = []BlobRef{{Kind: BlobGeoIP, SHA256: [32]byte{9}, Size: 1, Name: "ru"}} }},
		{"repeated blob", func(c *Contents) { c.Blobs = []BlobRef{testGeoIP, testGeoIP} }},
		// recipients
		{"zero recipient key", func(c *Contents) {
			c.Recipients = append([]Recipient(nil), c.Recipients...)
			c.Recipients[0].Key = NodePublicKey{}
		}},
		{"low-order recipient key", func(c *Contents) {
			c.Recipients = append([]Recipient(nil), c.Recipients...)
			c.Recipients[0].Key = lowOrder
		}},
		{"repeated recipient key", func(c *Contents) {
			c.Recipients = append([]Recipient(nil), c.Recipients...)
			c.Recipients[1].Key = c.Recipients[0].Key
		}},
		{"two sections for one node", func(c *Contents) {
			c.Recipients = append([]Recipient(nil), c.Recipients...)
			c.Recipients[1].Section = c.Recipients[0].Section
		}},
		{"too many sections", func(c *Contents) { c.Recipients = make([]Recipient, maxSections+1) }},
		// node settings
		{"zero node id", entry(func(s *Section) { s.Node.ID = NodeID{} })},
		{"IPv4 network outside CGNAT", entry(func(s *Section) { s.Node.IPv4Network = netip.MustParsePrefix("10.0.0.0/8") })},
		{"IPv4 network wider than CGNAT", entry(func(s *Section) { s.Node.IPv4Network = netip.MustParsePrefix("100.0.0.0/8") })},
		{"IPv4 network not masked", entry(func(s *Section) { s.Node.IPv4Network = netip.MustParsePrefix("100.100.0.1/16") })},
		{"IPv6 network not ULA", entry(func(s *Section) { s.Node.IPv6Network = netip.MustParsePrefix("2001:db8::/48") })},
		{"IPv6 network in fc00::/8", entry(func(s *Section) { s.Node.IPv6Network = netip.MustParsePrefix("fc12:3456:789a::/48") })},
		{"IPv6 network not a /48", entry(func(s *Section) { s.Node.IPv6Network = netip.MustParsePrefix("fd12:3456::/32") })},
		{"IPv6 network is IPv4", entry(func(s *Section) { s.Node.IPv6Network = netip.MustParsePrefix("100.100.0.0/16") })},
		{"no IPv6 network", entry(func(s *Section) { s.Node.IPv6Network = netip.Prefix{} })},
		{"address outside network", entry(func(s *Section) { s.Node.IPv4 = netip.MustParseAddr("100.101.0.1") })},
		{"no IPv6 address", entry(func(s *Section) { s.Node.IPv6 = netip.Addr{} })},
		// what can't run yet
		{"LAN on a relay", entry(func(s *Section) { s.Node.LAN = true })},
		{"tunnel on an exit node", exit(func(s *Section) { s.Node.Tunnel = true })},
		{"relay on a member's node", device(func(s *Section) { s.Node.Relay = true })},
		{"egress on a member's node", device(func(s *Section) { s.Node.Egress = true })},
		{"rules with tunnel off", device(func(s *Section) { s.Node.Tunnel = false })},
		{"a member's node listens", device(func(s *Section) {
			s.Node.Listeners = []Listener{{Transport: "udp", Address: netip.MustParseAddrPort("[::]:51820")}}
		})},
		// a hidden node: no link with a device either way, nobody passes for
		// another, its address under no other id
		{"device links to a relay whose ingress goes off", entry(func(s *Section) { s.Node.Ingress = false })},
		{"device dials by an egress interface", device(func(s *Section) {
			e := s.Links[0].Endpoints[0]
			e.ByEgressInterface = true
			s.Links[0] = Link{Peer: s.Links[0].Peer, Endpoints: []Endpoint{e}}
		})},
		{"device dials a hidden node", device(func(s *Section) {
			s.Links = append(s.Links, Link{Peer: exitID, Endpoints: []Endpoint{
				{Transport: "udp", Address: netip.MustParseAddrPort("192.0.2.99:4500"), Credential: []byte("the exit's secret")},
			}})
		})},
		{"a hidden node lists a device's inbound link", exit(func(s *Section) {
			s.Inbound = append(s.Inbound, InboundLink{Peer: deviceID, Transport: "udp", Credential: []byte("a device's secret")})
		})},
		{"a hidden node dials a device", exit(func(s *Section) {
			s.Links = append(s.Links, Link{Peer: deviceID, Endpoints: []Endpoint{
				{Transport: "udp", Address: netip.MustParseAddrPort("192.0.2.30:51820"), Credential: []byte("a device's secret")},
			}})
		})},
		{"device accepts a hidden node", device(func(s *Section) {
			s.Inbound = append(s.Inbound, InboundLink{Peer: exitID, WithoutIngress: true, Transport: "udp", Credential: []byte("the exit's secret")})
		})},
		{"device passes for a node that needs no ingress", exit(func(s *Section) {
			s.Inbound = append(s.Inbound, InboundLink{Peer: deviceID, WithoutIngress: true, Transport: "udp", Credential: []byte("a device's secret")})
		})},
		{"device dials where others dial a hidden node", device(func(s *Section) {
			e := s.Links[0].Endpoints[0]
			e.Address = netip.AddrPortFrom(exitDialed.Addr(), 9999) // the IP, under the entry's id
			s.Links[0] = Link{Peer: s.Links[0].Peer, Endpoints: []Endpoint{e}}
		})},
		{"device dials where a hidden node listens", func(c *Contents) {
			exit(func(s *Section) {
				s.Node.Listeners[0].Address = netip.MustParseAddrPort("198.51.100.77:4500")
			})(c)
			device(func(s *Section) {
				e := s.Links[0].Endpoints[0]
				e.Address = netip.MustParseAddrPort("198.51.100.77:4500")
				s.Links[0] = Link{Peer: s.Links[0].Peer, Endpoints: []Endpoint{e}}
			})(c)
		}},
		// listeners
		{"bad transport name", entry(func(s *Section) { s.Node.Listeners[0].Transport = "UDP" })},
		{"transport name starts with a digit", entry(func(s *Section) { s.Node.Listeners[0].Transport = "4udp" })},
		{"long transport name", entry(func(s *Section) { s.Node.Listeners[0].Transport = string(bytes.Repeat([]byte("a"), 33)) })},
		{"listener without address", entry(func(s *Section) { s.Node.Listeners[0].Address = netip.AddrPort{} })},
		{"reality listener without address", entry(func(s *Section) { s.Node.Listeners[0] = Listener{Transport: "reality"} })},
		{"listener port zero", entry(func(s *Section) { s.Node.Listeners[0].Address = netip.MustParseAddrPort("0.0.0.0:0") })},
		{"listener with a zone", entry(func(s *Section) { s.Node.Listeners[0].Address = netip.MustParseAddrPort("[fe80::1%eth0]:4500") })},
		{"listener on IPv4-mapped IPv6", entry(func(s *Section) { s.Node.Listeners[0].Address = netip.MustParseAddrPort("[::ffff:192.0.2.1]:4500") })},
		{"listener repeated", entry(func(s *Section) { s.Node.Listeners = append(s.Node.Listeners, s.Node.Listeners[0]) })},
		{"listener settings too long", entry(func(s *Section) { s.Node.Listeners[0].Settings = make([]byte, maxSettings+1) })},
		// inbound links
		{"inbound from self", entry(func(s *Section) { s.Inbound[0].Peer = entryID })},
		{"inbound repeated", entry(func(s *Section) { s.Inbound = append(s.Inbound, s.Inbound[0]) })},
		{"inbound without credential", entry(func(s *Section) { s.Inbound[0].Credential = nil })},
		{"inbound credential too long", entry(func(s *Section) { s.Inbound[0].Credential = make([]byte, maxCredential+1) })},
		{"inbound settings too long", entry(func(s *Section) { s.Inbound[0].Settings = make([]byte, maxSettings+1) })},
		{"inbound shaping too long", entry(func(s *Section) { s.Inbound[0].Shaping = make([]byte, maxSettings+1) })},
		{"inbound shaping undecodable", entry(func(s *Section) { s.Inbound[0].Shaping = []byte("pad=buckets") })},
		{"inbound shaping with an unknown field", entry(func(s *Section) { s.Inbound[0].Shaping = append(bytes.Clone(bucketShaping), 0xf8, 0x06, 0x01) })},
		{"previous credential shared", entry(func(s *Section) {
			s.Inbound[3].Previous = &PreviousCredential{Credential: s.Inbound[1].Credential, Until: time.Unix(1, 0)}
		})},
		{"previous credentials shared", entry(func(s *Section) { s.Inbound[3].Previous = s.Inbound[1].Previous })},
		{"previous credential without an end", entry(func(s *Section) {
			s.Inbound[0].Previous = &PreviousCredential{Credential: []byte("old"), Until: time.Unix(0, 0)}
		})},
		{"previous credential empty", device(func(s *Section) {
			e := s.Links[0].Endpoints[0]
			e.Previous = &PreviousCredential{Until: time.Unix(1, 0)}
			s.Links[0] = Link{Peer: s.Links[0].Peer, Endpoints: []Endpoint{e}}
		})},
		{"inbound credential shared", entry(func(s *Section) { s.Inbound[3].Credential = s.Inbound[1].Credential })},
		// places
		{"place on a device", device(func(s *Section) { s.Places = f.contents.Recipients[0].Section.Places })},
		{"place on a node with ingress off", exit(func(s *Section) {
			s.Places = []Place{{Node: NodeID{7}, Transport: "udp", Credential: []byte("its secret"), Until: time.Unix(1, 0)}}
		})},
		{"place on a member's node with ingress on", device(func(s *Section) { s.Node.Ingress, s.Places = true, f.contents.Recipients[0].Section.Places })},
		{"place for self", entry(func(s *Section) { s.Places[0].Node = entryID })},
		{"place for nobody", entry(func(s *Section) { s.Places[0].Node = NodeID{} })},
		{"place for a device of the map", entry(func(s *Section) { s.Places[0].Node = deviceID })},
		{"place for a node another section names", func(c *Contents) {
			entry(func(s *Section) { s.Places[0].Node = NodeID{7, 7} })(c)
			device(func(s *Section) {
				s.Peers = append(s.Peers, Peer{
					ID: NodeID{7, 7}, WireGuardKey: WireGuardKey{1}, Addresses: []netip.Addr{netip.MustParseAddr("100.100.77.7")}, Paths: s.Peers[0].Paths,
				})
			})(c)
		}},
		{"two places for one machine", entry(func(s *Section) { s.Places[1].Node = s.Places[0].Node })},
		{"places for one machine on two servers", func(c *Contents) {
			place := f.contents.Recipients[0].Section.Places[0]
			exit(func(s *Section) { s.Node.Ingress = true; s.Places = []Place{place} })(c)
		}},
		{"place without a transport", entry(func(s *Section) { s.Places[0].Transport = "" })},
		{"place without a credential", entry(func(s *Section) { s.Places[0].Credential = nil })},
		{"place settings too long", entry(func(s *Section) { s.Places[0].Settings = make([]byte, maxSettings+1) })},
		{"place shaping undecodable", entry(func(s *Section) { s.Places[0].Shaping = []byte("pad=buckets") })},
		{"place without an end", entry(func(s *Section) { s.Places[0].Until = time.Unix(0, 0) })},
		{"place with an inbound link's credential", entry(func(s *Section) {
			s.Places[0].Transport, s.Places[0].Credential = s.Inbound[1].Transport, s.Inbound[1].Credential
		})},
		{"place with a previous credential", entry(func(s *Section) {
			s.Places[0].Transport, s.Places[0].Credential = s.Inbound[1].Transport, s.Inbound[1].Previous.Credential
		})},
		{"two places with one credential", entry(func(s *Section) { s.Places[1].Credential = s.Places[0].Credential })},
		{"too many places", entry(func(s *Section) {
			s.Places = nil
			for i := range MaxPlaces + 1 {
				s.Places = append(s.Places, Place{Node: NodeID{7, byte(i)}, Transport: "udp", Credential: []byte{7, byte(i)}, Until: time.Unix(1, 0)})
			}
		})},
		// routes
		{"route to self", entry(func(s *Section) { s.Routes = append(s.Routes, Route{Destination: entryID, NextHops: []NodeID{exitID}}) })},
		{"route to zero", entry(func(s *Section) { s.Routes = append(s.Routes, Route{NextHops: []NodeID{exitID}}) })},
		{"route repeated", entry(func(s *Section) { s.Routes = append(s.Routes, s.Routes[0]) })},
		{"route without next hops", entry(func(s *Section) { s.Routes[0].NextHops = nil })},
		{"next hop is self", entry(func(s *Section) { s.Routes[0].NextHops = []NodeID{entryID} })},
		{"next hop repeated", entry(func(s *Section) { s.Routes[0].NextHops = []NodeID{exitID, exitID} })},
		{"next hop not adjacent", entry(func(s *Section) { s.Routes[0].NextHops = []NodeID{{7, 7, 7}} })},
		// links
		{"link repeated", device(func(s *Section) { s.Links = append(s.Links, s.Links[0]) })},
		{"link without endpoints", device(func(s *Section) { s.Links[0] = Link{Peer: s.Links[0].Peer} })},
		{"endpoint without address", device(func(s *Section) {
			s.Links[0] = Link{Peer: s.Links[0].Peer, Endpoints: []Endpoint{{Transport: "udp", Credential: []byte{1}}}}
		})},
		{"reality endpoint without address", device(func(s *Section) {
			s.Links[0] = Link{Peer: s.Links[0].Peer, Endpoints: []Endpoint{{Transport: "reality", Credential: []byte{1}}}}
		})},
		{"endpoint to an unspecified address", device(func(s *Section) {
			s.Links[0] = Link{Peer: s.Links[0].Peer, Endpoints: []Endpoint{{Transport: "udp", Address: netip.MustParseAddrPort("0.0.0.0:4500"), Credential: []byte{1}}}}
		})},
		{"endpoint port zero", device(func(s *Section) {
			s.Links[0] = Link{Peer: s.Links[0].Peer, Endpoints: []Endpoint{{Transport: "udp", Address: netip.MustParseAddrPort("192.0.2.1:0"), Credential: []byte{1}}}}
		})},
		{"endpoint repeated", device(func(s *Section) {
			s.Links[0] = Link{Peer: s.Links[0].Peer, Endpoints: append(s.Links[0].Endpoints, s.Links[0].Endpoints[0])}
		})},
		{"endpoint settings too long", device(func(s *Section) {
			e := s.Links[0].Endpoints[0]
			e.Settings = make([]byte, maxSettings+1)
			s.Links[0] = Link{Peer: s.Links[0].Peer, Endpoints: []Endpoint{e}}
		})},
		{"endpoint shaping too long", device(func(s *Section) {
			e := s.Links[0].Endpoints[0]
			e.Shaping = make([]byte, maxSettings+1)
			s.Links[0] = Link{Peer: s.Links[0].Peer, Endpoints: []Endpoint{e}}
		})},
		{"endpoint shaping invalid", device(func(s *Section) {
			e := s.Links[0].Endpoints[0]
			e.Shaping = []byte{0x0a, 0x04, 0x08, 0x80, 0x02, 0x08} // buckets: 256, then a truncated size
			s.Links[0] = Link{Peer: s.Links[0].Peer, Endpoints: []Endpoint{e}}
		})},
		{"link of fallbacks only", device(func(s *Section) {
			s.Links[0].Endpoints = slices.Clone(s.Links[0].Endpoints[:1])
			s.Links[0].Endpoints[0].FallbackOnly = true
		})},
		{"endpoint after a fallback", device(func(s *Section) {
			es := slices.Clone(s.Links[0].Endpoints)
			es = append(es, es[1])
			es[2].Address = netip.MustParseAddrPort("192.0.2.77:443")
			es[2].FallbackOnly = false
			s.Links[0].Endpoints = es
		})},
		// peers
		{"peer is self", device(func(s *Section) { s.Peers[0].ID = s.Node.ID })},
		{"peer repeated", device(func(s *Section) { s.Peers = append(s.Peers, s.Peers[0]) })},
		{"peer without WireGuard key", device(func(s *Section) { s.Peers[0].WireGuardKey = WireGuardKey{} })},
		{"peer without addresses", device(func(s *Section) { s.Peers[0].Addresses = nil })},
		{"peer address outside overlay", device(func(s *Section) { s.Peers[0].Addresses = []netip.Addr{netip.MustParseAddr("192.0.2.1")} })},
		{"peer address repeated", device(func(s *Section) {
			s.Peers[0].Addresses = []netip.Addr{s.Peers[0].Addresses[0], s.Peers[0].Addresses[0]}
		})},
		{"peer address taken by another peer", device(func(s *Section) { s.Peers[1].Addresses = s.Peers[0].Addresses })},
		{"peer address is the node's own", device(func(s *Section) { s.Peers[0].Addresses = []netip.Addr{s.Node.IPv4} })},
		{"peer without paths", device(func(s *Section) { s.Peers[0].Paths = nil })},
		{"path through self", device(func(s *Section) { s.Peers[0].Paths = []Path{{FirstHop: s.Node.ID}} })},
		{"path repeated", device(func(s *Section) { s.Peers[0].Paths = []Path{s.Peers[0].Paths[0], s.Peers[0].Paths[0]} })},
		{"first hop not adjacent", device(func(s *Section) { s.Peers[0].Paths = []Path{{FirstHop: exitID}} })},
		// blobs
		{"blob not in the header", device(func(s *Section) { s.Blobs = []BlobRef{{Kind: BlobGeoIP, SHA256: [32]byte{9}, Size: 1, Name: "x"}} })},
		{"blob kind differs from the header", device(func(s *Section) {
			s.Blobs = []BlobRef{{Kind: BlobGeoSite, SHA256: testGeoIP.SHA256, Size: testGeoIP.Size}}
		})},
		{"blob repeated", device(func(s *Section) { s.Blobs = append(s.Blobs, s.Blobs[0]) })},
		// rules
		{"rule with unknown matcher", device(func(s *Section) { s.Rules[0].Match.Kind = 9 })},
		{"rule with unknown action", device(func(s *Section) { s.Rules[0].Action.Kind = 9 })},
		{"default with an argument", device(func(s *Section) { s.Rules[4].Match.Value = "x" })},
		{"cidr with host bits", device(func(s *Section) { s.Rules[3].Match.Prefix = netip.MustParsePrefix("2001:db8::1/32") })},
		{"cidr without prefix", device(func(s *Section) { s.Rules[3].Match.Prefix = netip.Prefix{} })},
		{"cidr inside IPv4-mapped IPv6", device(func(s *Section) { s.Rules[3].Match.Prefix = netip.MustParsePrefix("::ffff:10.0.0.0/104") })},
		{"geoip list without a blob", device(func(s *Section) { s.Rules[2].Match.Value = "de" })},
		{"geoip list name invalid", device(func(s *Section) { s.Rules[2].Match.Value = "RU" })},
		{"geosite list without a blob", device(func(s *Section) { s.Rules[2].Match = Match{Kind: MatchGeoSite, Value: "ru"} })},
		{"domain invalid", device(func(s *Section) { s.Rules[1].Match.Value = "Example.RU" })},
		{"domain with an empty label", device(func(s *Section) { s.Rules[1].Match.Value = "example..ru" })},
		{"no default rule last", device(func(s *Section) { s.Rules = s.Rules[:4] })},
		{"chain unknown", device(func(s *Section) { s.Rules[4].Action = ToChain("de") })},
		{"direct naming a chain", device(func(s *Section) { s.Rules[0].Action.Chain = "nl" })},
		{"chain name invalid", device(func(s *Section) { s.Chains[0].Name = "NL" })},
		{"chain repeated", device(func(s *Section) { s.Chains = append(s.Chains, s.Chains[0]) })},
		{"chain exit not a peer", device(func(s *Section) { s.Chains[0].ExitNode = NodeID{7, 7, 7} })},
		{"chain exit is the node", device(func(s *Section) { s.Chains[0].ExitNode = s.Node.ID })},
		{"chain exit without egress", func(c *Contents) {
			c.Recipients = append([]Recipient(nil), c.Recipients...)
			c.Recipients[1].Section.Node.Egress = false
		}},
		{"chain exit is a device", device(func(s *Section) { s.Chains[0].ExitNode = f.contents.Recipients[3].Section.Node.ID })},
		{"two chains to one exit", device(func(s *Section) { s.Chains = append(s.Chains, Chain{Name: "nl2", ExitNode: exitID}) })},
		{"preset domestic without a blob", device(func(s *Section) { s.Presets.Domestic = "de" })},
		{"preset chain unknown", device(func(s *Section) { s.Presets.Chain = "de" })},
		{"exit offered is no chain", device(func(s *Section) { s.Presets.Exits = []string{"nl", "de"} })},
		{"exit offered twice", device(func(s *Section) { s.Presets.Exits = []string{"nl", "nl"} })},
		{"two geoip blobs with one name", device(func(s *Section) {
			s.Blobs = append(s.Blobs, BlobRef{Kind: BlobGeoIP, SHA256: testGeoSite.SHA256, Size: testGeoSite.Size, Name: "ru"})
		})},
		// names
		{"names for a node with LAN and tunnel off", exit(func(s *Section) { s.SpaceName = "home" })},
		{"a node with LAN and tunnel off learns its name", entry(func(s *Section) { s.Node.Name = "entry" })},
		{"a node with LAN and tunnel off learns a peer's name", entry(func(s *Section) { s.Peers[0].Name = "a-device" })},
		{"names without a space name", device(func(s *Section) { s.SpaceName = "" })},
		{"space name not a label", device(func(s *Section) { s.SpaceName = "home.lan" })},
		{"node name not a label", device(func(s *Section) { s.Node.Name = "Laptop" })},
		{"peer name ending in a dash", device(func(s *Section) { s.Peers[0].Name = "entry-" })},
		{"peer name too long", device(func(s *Section) { s.Peers[0].Name = strings.Repeat("a", 64) })},
		{"two peers with one name", device(func(s *Section) { s.Peers[1].Name = s.Peers[0].Name })},
		{"a peer with the node's name", device(func(s *Section) { s.Peers[0].Name = s.Node.Name })},
		// outside
		{"a relay without TLS", relay(func(r *NostrRelay) { r.URL = "ws://relay.example.net" })},
		{"a relay without a host", relay(func(r *NostrRelay) { r.URL = "wss://:443" })},
		{"a relay without an address", relay(func(r *NostrRelay) { r.Address = netip.AddrPort{} })},
		{"a Nostr relay twice", device(func(s *Section) { s.Outside.NostrRelays = slices.Repeat(s.Outside.NostrRelays, 2) })},
		{"a STUN server without a port", stun("203.0.113.200:0")},
		{"a STUN server on IPv6", stun("[2001:db8::1]:3478")},
		{"a STUN server twice", stun("203.0.113.200:3478", "203.0.113.200:3478")},
		{"too many STUN servers", device(func(s *Section) {
			s.Outside.STUN = nil
			for i := range uint16(maxOutside + 1) {
				s.Outside.STUN = append(s.Outside.STUN, netip.AddrPortFrom(netip.MustParseAddr("203.0.113.200"), 1+i))
			}
		})},
		// size
		{"section too large", device(func(s *Section) {
			for i := range 1100 {
				id := NodeID{byte(i), byte(i >> 8), 1}
				s.Links = append(s.Links, Link{Peer: id, Endpoints: []Endpoint{{Transport: "udp", Address: netip.MustParseAddrPort("192.0.2.1:1"), Credential: make([]byte, maxCredential)}}})
			}
		})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := f.contents
			tt.mutate(&c)
			if _, err := Build(f.signing, c); !errors.Is(err, ErrInvalidContents) {
				t.Errorf("err = %v, want ErrInvalidContents", err)
			}
		})
	}
	if _, err := Build(f.signing[:10], f.contents); !errors.Is(err, ErrInvalidContents) {
		t.Errorf("short signing key: err = %v, want ErrInvalidContents", err)
	}
	if _, err := Build(f.signing, f.contents); err != nil {
		t.Fatalf("control: the unmodified contents fail: %v", err)
	}
}

// A transport that needs no address does without, in a device's map and in an
// entry node's, but a wrong address stays wrong. A hidden node that is linked so hides
// no other.
func TestATransportMayHaveNoAddress(t *testing.T) {
	build := func(at string, address netip.AddrPort) error {
		f := newFixture(t, 2, 2) // 0 entry (ingress on), 1 exit (ingress off), 2 and 3 devices
		e := Endpoint{Transport: "pigeon", Address: address, Credential: []byte{1}, Settings: []byte("the pigeon's own"), FallbackOnly: true}
		entry, device := &f.contents.Recipients[0].Section, &f.contents.Recipients[2].Section
		if at != "endpoint" {
			entry.Node.Listeners = append(entry.Node.Listeners, Listener{Transport: e.Transport, Address: address, Settings: e.Settings})
		}
		if at != "listener" {
			entry.Links[0].Endpoints = append(entry.Links[0].Endpoints, e)
			device.Links[0].Endpoints = append(device.Links[0].Endpoints, e)
		}
		m, err := Build(f.signing, f.contents)
		if err != nil {
			return err
		}
		s, err := f.verify(t, m).Open(f.keys[2])
		if err != nil {
			t.Fatal(err)
		}
		if got := s.Links[0].Endpoints; at != "listener" && !reflect.DeepEqual(got[len(got)-1], e) {
			t.Errorf("read %+v, want %+v", got[len(got)-1], e)
		}
		return nil
	}
	if err := build("both", netip.AddrPort{}); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"192.0.2.1:0", "[fe80::1%eth0]:4500", "[::ffff:192.0.2.1]:4500"} {
		for _, at := range []string{"endpoint", "listener"} {
			if err := build(at, netip.MustParseAddrPort(bad)); !errors.Is(err, ErrInvalidContents) {
				t.Errorf("%s at %s: %v, want ErrInvalidContents", at, bad, err)
			}
		}
	}
}

func mustKey(t testing.TB, s string) NodePublicKey {
	t.Helper()
	k, err := parseHex[NodePublicKey]("key", s)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// The builder applies the same shaping rules as the transport port.
func TestCheckSettingsDecodesShaping(t *testing.T) {
	for _, b := range [][]byte{nil, bucketShaping, randomShaping} {
		if err := checkSettings(nil, b); err != nil {
			t.Errorf("real shaping refused: %v", err)
		}
	}
	for name, tc := range map[string]struct {
		b    []byte
		want error
	}{
		"garbage":       {[]byte("pad=buckets"), shaping.ErrInvalid},
		"truncated":     {[]byte{0x0a, 0x04, 0x08, 0x80, 0x02, 0x08}, shaping.ErrInvalid},
		"descending":    {[]byte{0x0a, 0x05, 0x08, 0x80, 0x02, 0x08, 0x10}, shaping.ErrInvalid},
		"unknown field": {append(bytes.Clone(bucketShaping), 0xf8, 0x06, 0x01), shaping.ErrUnsupported},
	} {
		if err := checkSettings(nil, tc.b); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}

// Build keeps what needs ingress out of the section of a node without it, and the node
// checks anyway (for maps it can't trust that far, a guest space's). The switches
// survive the trip.
func TestIngressOffRefusesLinksThatNeedIt(t *testing.T) {
	for _, ingress := range []bool{false, true} {
		for _, without := range []bool{false, true} {
			n := NodeSettings{Switches: Switches{Ingress: ingress}}
			if got := n.AcceptsInbound(InboundLink{WithoutIngress: without}); got != (ingress || without) {
				t.Errorf("ingress %v, a link that needs none %v: accepted %v", ingress, without, got)
			}
		}
	}

	f := newFixture(t, 2, 2) // 0 entry (ingress on), 1 exit (egress on), 2 and 3 devices
	m := f.verify(t, f.build(t))
	for i, key := range f.keys {
		got, err := m.Open(key)
		if err != nil {
			t.Fatalf("recipient %d: %v", i, err)
		}
		if want := f.contents.Recipients[i].Section.Node.Switches; got.Node.Switches != want {
			t.Errorf("recipient %d: %+v, want %+v", i, got.Node.Switches, want)
		}
	}
}

// Two members' nodes link by p2p with ingress off, and with it on.
func TestP2PBetweenNodesThatTalkNeedsNoIngress(t *testing.T) {
	for _, tc := range []struct {
		name             string
		ingress, without bool
		transport        string
		ok               bool
	}{
		{"off", false, true, "p2p", true},
		{"on", true, true, "p2p", true},
		{"by another transport", false, false, "pigeon", false},
		{"by another transport that says it needs none", false, true, "pigeon", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 1, 2)
			a, b := &f.contents.Recipients[1].Section, &f.contents.Recipients[2].Section
			b.Node.Ingress = tc.ingress
			a.Links = append(a.Links, Link{Peer: b.Node.ID, Endpoints: []Endpoint{{Transport: tc.transport, Credential: []byte{1}}}})
			b.Inbound = append(b.Inbound, InboundLink{Peer: a.Node.ID, Transport: tc.transport, Credential: []byte{1}, WithoutIngress: tc.without})
			if _, err := Build(f.signing, f.contents); (err == nil) != tc.ok {
				t.Errorf("err = %v", err)
			}
		})
	}
}
