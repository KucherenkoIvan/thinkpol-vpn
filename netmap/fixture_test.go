package netmap

import (
	"crypto/ed25519"
	"fmt"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
)

// Shaping as the admin app encodes it: entry nodes pad what they send to
// devices to buckets, devices pad at random.
var (
	bucketShaping = mustMarshal(transport.Shaping{Padding: transporttest.Buckets(128, 256, 512, 1024, 1452)})
	randomShaping = mustMarshal(transport.Shaping{Padding: transport.Padding{Mode: transport.PadRandom, Max: 64}})
)

func mustMarshal(s transport.Shaping) []byte {
	b, err := s.Marshal()
	if err != nil {
		panic(err)
	}
	return b
}

// fixture is a space wired the way maps will be:
//   - servers form a mesh: each dials every later server;
//   - with two or more servers the last one is an exit that devices can't
//     reach (egress on, ingress off) and the others are entries (ingress
//     on); one server is just an entry;
//   - every device dials every entry over udp and tls (two endpoints) and
//     has a direct path to it; other devices and the exit are reached with
//     the entries as candidate first hops;
//   - entries route to devices directly and to the exit, the first entry
//     through a hop group of the next two when there are four servers or
//     more;
//   - every entry has a place, and a declined one;
//   - every link has a previous credential, tls with settings of its own;
//   - devices use a named GeoIP blob (and don't listen: no direct paths
//     but p2p between devices yet);
//   - with an exit, devices have routing rules sending all but local and
//     domestic destinations through a chain to it.
type fixture struct {
	signing  ed25519.PrivateKey
	recovery ed25519.PrivateKey
	keys     []NodePrivateKey // keys[i] opens contents.Recipients[i]
	contents Contents
}

var (
	testIPv4Net = netip.MustParsePrefix("100.100.0.0/16")
	testIPv6Net = netip.MustParsePrefix("fd12:3456:789a::/48")
	testGeoIP   = BlobRef{Kind: BlobGeoIP, SHA256: [32]byte{1, 2, 3}, Size: 4096}
	testGeoSite = BlobRef{Kind: BlobGeoSite, SHA256: [32]byte{4, 5, 6}, Size: 2048}
)

func newKeyPair(t testing.TB) ed25519.PrivateKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return priv
}

func newFixture(t testing.TB, servers, devices int) *fixture {
	t.Helper()
	f := &fixture{signing: newKeyPair(t), recovery: newKeyPair(t)}
	f.contents = Contents{
		SpaceID:     NewSpaceID(),
		Version:     1,
		RecoveryKey: f.recovery.Public().(ed25519.PublicKey),
		Blobs:       []BlobRef{testGeoIP, testGeoSite},
	}
	n := servers + devices
	ids := make([]NodeID, n)
	wg := make([]WireGuardKey, n)
	for i := range n {
		ids[i] = NewNodeID()
		wg[i] = WireGuardKey(GenerateNodeKey().Public()) // any 32 non-zero bytes
	}
	addrs := func(i int) []netip.Addr {
		v4 := testIPv4Net.Addr().As4()
		v4[2], v4[3] = byte((i+1)>>8), byte(i+1)
		v6 := testIPv6Net.Addr().As16()
		v6[14], v6[15] = byte((i+1)>>8), byte(i+1)
		return []netip.Addr{netip.AddrFrom4(v4), netip.AddrFrom16(v6)}
	}
	cred := func(a, b int, transport string) []byte {
		return []byte(fmt.Sprintf("%s-link-key-%d-%d-0123456789abcdef", transport, min(a, b), max(a, b)))
	}
	previous := func(a, b int, transport, settings string) *PreviousCredential {
		p := &PreviousCredential{Credential: []byte(fmt.Sprintf("old-%d-%d", min(a, b), max(a, b))), Until: time.Unix(1_800_000_000, 0)}
		if settings != "" {
			p.Settings = []byte(settings)
		}
		if transport == "udp" {
			p.Credential = append(p.Credential, "-0123456789abcdefghijkl"...) // 32 bytes, as udp's are
		}
		return p
	}
	exit := -1
	if servers >= 2 {
		exit = servers - 1
	}
	var entries []int
	for i := range servers {
		if i != exit {
			entries = append(entries, i)
		}
	}
	isDevice := func(i int) bool { return i >= servers }
	viaEntries := func() []Path {
		var p []Path
		for _, e := range entries {
			p = append(p, Path{FirstHop: ids[e]})
		}
		return p
	}

	sections := make([]Section, n)
	for i := range n {
		a := addrs(i)
		sections[i].Node = NodeSettings{
			ID: ids[i], IPv4: a[0], IPv6: a[1],
			IPv4Network: testIPv4Net, IPv6Network: testIPv6Net, MaxOverlayMTU: 1280,
		}
	}
	peer := func(i int, paths []Path) Peer {
		return Peer{ID: ids[i], WireGuardKey: wg[i], Addresses: addrs(i), Paths: paths, Sleeps: i >= servers}
	}

	for i := range servers {
		s := &sections[i]
		s.Node.Listeners = []Listener{
			{Transport: "udp", Address: netip.MustParseAddrPort("0.0.0.0:4500")},
			{Transport: "tls", Address: netip.MustParseAddrPort("[::]:443"), Settings: []byte("camouflage=www.example.org")},
		}
		for j := i + 1; j < servers; j++ {
			s.Links = append(s.Links, Link{Peer: ids[j], Suspend: new(j%2 == 0), Endpoints: []Endpoint{
				{Transport: "udp", Address: netip.MustParseAddrPort(fmt.Sprintf("198.51.100.%d:4500", j+1)), Credential: cred(i, j, "udp"), Previous: previous(i, j, "udp", ""), ByEgressInterface: true},
			}})
			sections[j].Inbound = append(sections[j].Inbound, InboundLink{
				Peer: ids[i], WithoutIngress: true, Transport: "udp", Credential: cred(i, j, "udp"), Previous: previous(i, j, "udp", ""),
			})
		}
	}
	if exit >= 0 {
		sections[exit].Node.Egress = true
	}
	for _, e := range entries {
		s := &sections[e]
		s.Node.Ingress, s.Node.Relay = true, true
		for d := servers; d < n; d++ {
			s.Inbound = append(s.Inbound,
				InboundLink{Peer: ids[d], Transport: "udp", Credential: cred(e, d, "udp"), LinkMTU: 1400, Previous: previous(e, d, "udp", "")},
				InboundLink{Peer: ids[d], Transport: "tls", Credential: cred(e, d, "tls"), Settings: []byte("sni=www.example.org"), Shaping: bucketShaping, Previous: previous(e, d, "tls", "")},
			)
			s.Peers = append(s.Peers, peer(d, []Path{{FirstHop: ids[d]}}))
			s.Routes = append(s.Routes, Route{Destination: ids[d], NextHops: []NodeID{ids[d]}, Follow: true})
		}
		for i, declined := range []bool{false, true} {
			s.Places = append(s.Places, Place{
				Node: NewNodeID(), Transport: "udp", Credential: []byte(fmt.Sprintf("place-%d-%d-0123456789abcdefghijkl", e, i)),
				Settings: []byte("sni=www.example.org"), Shaping: bucketShaping, Until: time.Unix(1_800_000_000, 0), Declined: declined,
			})
		}
		if exit >= 0 {
			hops := []NodeID{ids[exit]}
			if e == 0 && servers >= 4 {
				hops = []NodeID{ids[1], ids[2]} // a hop group in the middle
			}
			s.Routes = append(s.Routes, Route{Destination: ids[exit], NextHops: hops})
		}
	}
	if exit >= 0 {
		for d := servers; d < n; d++ {
			p := peer(d, viaEntries())
			p.Follow, p.ExitOnly = true, d%2 == 0
			sections[exit].Peers = append(sections[exit].Peers, p)
		}
	}
	for d := servers; d < n; d++ {
		s := &sections[d]
		s.Node.LAN, s.Node.Tunnel = true, true
		s.Blobs = []BlobRef{{Kind: BlobGeoIP, SHA256: testGeoIP.SHA256, Size: testGeoIP.Size, Name: "ru"}}
		for _, e := range entries {
			s.Links = append(s.Links, Link{Peer: ids[e], Endpoints: []Endpoint{
				{Transport: "udp", Address: netip.MustParseAddrPort(fmt.Sprintf("203.0.113.%d:4500", e+1)), Credential: cred(e, d, "udp"), LinkMTU: 1400, Previous: previous(e, d, "udp", "")},
				{Transport: "tls", Address: netip.MustParseAddrPort(fmt.Sprintf("[2001:db8::%x]:443", e+1)), Credential: cred(e, d, "tls"), Settings: []byte("pin=sha256:abcd"), Shaping: randomShaping, Previous: previous(e, d, "tls", "pin=sha256:1234"), FallbackOnly: true},
			}})
			s.Peers = append(s.Peers, peer(e, []Path{{FirstHop: ids[e]}}))
		}
		if len(entries) == 0 {
			continue
		}
		if exit >= 0 {
			p := peer(exit, viaEntries())
			p.Fastest = true
			s.Peers = append(s.Peers, p)
			s.Chains = []Chain{{Name: "nl", ExitNode: ids[exit]}}
			s.Rules = []Rule{
				{Match{Kind: MatchLocal}, Direct},
				{Match{Kind: MatchDomainSuffix, Value: "example.ru"}, Direct},
				{Match{Kind: MatchGeoIP, Value: "ru"}, Direct},
				{Match{Kind: MatchCIDR, Prefix: netip.MustParsePrefix("2001:db8::/32")}, Block},
				{Match{Kind: MatchDefault}, ToChain("nl")},
			}
			s.Presets = RulePresets{Domestic: "ru", Chain: "nl", Exits: []string{"nl"}}
		}
		for o := servers; o < n; o++ {
			if o != d && isDevice(o) {
				p := peer(o, viaEntries())
				p.Hears = true
				s.Peers = append(s.Peers, p)
			}
		}
		s.Outside = Outside{
			STUN:        []netip.AddrPort{netip.MustParseAddrPort("203.0.113.200:3478")},
			NostrRelays: []NostrRelay{{URL: "wss://relay.example.net", Address: netip.MustParseAddrPort("203.0.113.201:443")}, {URL: "wss://example.net:444/nostr", Address: netip.MustParseAddrPort("203.0.113.201:444")}},
		}
		s.SpaceName, s.Node.Name = "home", fmt.Sprintf("node-%d", d)
		for i := range s.Peers {
			s.Peers[i].Name = fmt.Sprintf("node-%d", slices.Index(ids, s.Peers[i].ID))
		}
	}

	for i := range n {
		key := GenerateNodeKey()
		f.keys = append(f.keys, key)
		f.contents.Recipients = append(f.contents.Recipients, Recipient{Key: key.Public(), Section: sections[i]})
	}
	return f
}

func (f *fixture) build(t testing.TB) []byte {
	t.Helper()
	env, err := Build(f.signing, f.contents)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func (f *fixture) signingPublic() ed25519.PublicKey {
	return f.signing.Public().(ed25519.PublicKey)
}

func (f *fixture) trust() Trust {
	return Trust{SpaceID: f.contents.SpaceID, SigningKey: f.signingPublic(), RecoveryKey: f.contents.RecoveryKey}
}

func (f *fixture) verify(t testing.TB, env []byte) *Map {
	t.Helper()
	m, err := Verify(env, f.trust())
	if err != nil {
		t.Fatal(err)
	}
	return m
}
