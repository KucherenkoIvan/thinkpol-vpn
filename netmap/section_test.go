package netmap

import (
	"net/netip"
	"testing"

	netmapv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/netmap/v1"
)

// TestSectionFromProtoIsStrict: every value has exactly one accepted
// encoding, so two nodes never read one section differently.
func TestSectionFromProtoIsStrict(t *testing.T) {
	f := newFixture(t, 4, 2)
	h := Header{SpaceID: f.contents.SpaceID, Version: 1}
	entry := f.contents.Recipients[0].Section
	device := f.contents.Recipients[4].Section
	good := func(s *Section) func() *netmapv1.Section {
		return func() *netmapv1.Section { return sectionToProto(s, &h) }
	}
	for _, s := range []*Section{&entry, &device} {
		got, err := sectionFromProto(good(s)())
		if err != nil || got.wellFormed() != nil {
			t.Fatalf("control: %v", err)
		}
	}

	tests := []struct {
		name   string
		of     *Section
		mutate func(pb *netmapv1.Section)
	}{
		{"no node settings", &device, func(pb *netmapv1.Section) { pb.Node = nil }},
		{"short node id", &device, func(pb *netmapv1.Section) { pb.Node.Id = pb.Node.Id[:7] }},
		{"long node id", &device, func(pb *netmapv1.Section) { pb.Node.Id = append(pb.Node.Id, 0) }},
		{"IPv4 with leading zeros", &device, func(pb *netmapv1.Section) { pb.Node.AddressV4 = "100.100.000.005/16" }},
		{"IPv4 without a length", &device, func(pb *netmapv1.Section) { pb.Node.AddressV4 = "100.100.0.5" }},
		{"IPv6 upper case", &device, func(pb *netmapv1.Section) { pb.Node.AddressV6 = "FD12:3456:789A::5/48" }},
		{"IPv6 not compressed", &device, func(pb *netmapv1.Section) { pb.Node.AddressV6 = "fd12:3456:789a:0:0:0:0:5/48" }},
		{"IPv6 with zone", &device, func(pb *netmapv1.Section) { pb.Node.AddressV6 = "fd12:3456:789a::5%eth0/48" }},
		{"length with leading zero", &device, func(pb *netmapv1.Section) { pb.Node.AddressV6 = "fd12:3456:789a::5/048" }},
		{"peer id short", &device, func(pb *netmapv1.Section) { pb.Peers[0].Id = []byte{1} }},
		{"WireGuard key short", &device, func(pb *netmapv1.Section) { pb.Peers[0].WireguardPublicKey = pb.Peers[0].WireguardPublicKey[:31] }},
		{"peer address not canonical", &device, func(pb *netmapv1.Section) { pb.Peers[0].Addresses[1] = "FD12:3456:789A::3" }},
		{"peer address empty", &device, func(pb *netmapv1.Section) { pb.Peers[0].Addresses[1] = "" }},
		{"first hop short", &device, func(pb *netmapv1.Section) { pb.Peers[0].Paths[0].FirstHop = []byte{1, 2} }},
		{"first hop zero", &device, func(pb *netmapv1.Section) { pb.Peers[0].Paths[0].FirstHop = make([]byte, 8) }},
		{"link peer missing", &device, func(pb *netmapv1.Section) { pb.Links[0].Peer = nil }},
		{"endpoint host name", &device, func(pb *netmapv1.Section) { pb.Links[0].Endpoints[0].Address = "entry.example.net:443" }},
		{"endpoint without host", &device, func(pb *netmapv1.Section) { pb.Links[0].Endpoints[0].Address = ":4500" }},
		{"endpoint IPv6 without brackets", &device, func(pb *netmapv1.Section) { pb.Links[0].Endpoints[1].Address = "2001:db8::1:443" }},
		{"endpoint IPv6 not canonical", &device, func(pb *netmapv1.Section) { pb.Links[0].Endpoints[1].Address = "[2001:DB8::1]:443" }},
		{"endpoint port with leading zero", &device, func(pb *netmapv1.Section) { pb.Links[0].Endpoints[0].Address = "203.0.113.1:04500" }},
		{"endpoint port too big", &device, func(pb *netmapv1.Section) { pb.Links[0].Endpoints[0].Address = "203.0.113.1:65536" }},
		{"endpoint with zone", &device, func(pb *netmapv1.Section) { pb.Links[0].Endpoints[1].Address = "[fe80::1%eth0]:443" }},
		{"listener host name", &entry, func(pb *netmapv1.Section) { pb.Node.Listeners[0].Address = "localhost:4500" }},
		{"listener without host", &entry, func(pb *netmapv1.Section) { pb.Node.Listeners[0].Address = ":4500" }},
		{"section blob hash short", &device, func(pb *netmapv1.Section) { pb.Blobs[0].Sha256 = []byte{1} }},
		{"section blob of size 0", &device, func(pb *netmapv1.Section) { pb.Blobs[0].Size = 0 }},
		{"inbound peer short", &entry, func(pb *netmapv1.Section) { pb.InboundAllowlist[0].Peer = []byte{1} }},
		{"place id short", &entry, func(pb *netmapv1.Section) { pb.Places[0].Node = []byte{1} }},
		{"place for a peer", &entry, func(pb *netmapv1.Section) { pb.Places[0].Node = pb.Peers[0].Id }},
		{"place for an inbound peer", &entry, func(pb *netmapv1.Section) { pb.Places[0].Node = pb.InboundAllowlist[0].Peer }},
		{"place repeated", &entry, func(pb *netmapv1.Section) { pb.Places[1].Node = pb.Places[0].Node }},
		{"route destination short", &entry, func(pb *netmapv1.Section) { pb.Routes[0].Destination = []byte{1} }},
		{"next hop short", &entry, func(pb *netmapv1.Section) { pb.Routes[0].NextHops[0] = []byte{1} }},
		{"next hop zero", &entry, func(pb *netmapv1.Section) { pb.Routes[0].NextHops[0] = make([]byte, 8) }},
		{"rule matcher unspecified", &device, func(pb *netmapv1.Section) { pb.RoutingRules[0].Match = 0 }},
		{"rule action unspecified", &device, func(pb *netmapv1.Section) { pb.RoutingRules[0].Action = 0 }},
		{"cidr not canonical", &device, func(pb *netmapv1.Section) { pb.RoutingRules[3].Value = "2001:DB8::/32" }},
		{"cidr not a prefix", &device, func(pb *netmapv1.Section) { pb.RoutingRules[3].Value = "2001:db8::" }},
		{"chain exit short", &device, func(pb *netmapv1.Section) { pb.Chains[0].ExitNode = []byte{1} }},
		{"chain exit is the node", &device, func(pb *netmapv1.Section) { pb.Chains[0].ExitNode = pb.Node.Id }},
		{"chain unnamed", &device, func(pb *netmapv1.Section) { pb.Chains[0].Name = "" }},
		{"chain repeated", &device, func(pb *netmapv1.Section) { pb.Chains = append(pb.Chains, pb.Chains[0]) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pb := good(tt.of)()
			tt.mutate(pb)
			s, err := sectionFromProto(pb)
			if err == nil {
				err = s.wellFormed()
			}
			if err == nil {
				t.Error("accepted")
			}
		})
	}
}

// TestReaderChecksOverlayAddresses: the masked network of each address
// must be the space's overlay network, so a node never takes an address
// outside the overlay ranges.
func TestReaderChecksOverlayAddresses(t *testing.T) {
	f := newFixture(t, 1, 1)
	h := Header{SpaceID: f.contents.SpaceID, Version: 1}
	device := f.contents.Recipients[1].Section
	tests := []struct {
		name   string
		v4, v6 string
		ok     bool
	}{
		{"control", "100.100.0.2/16", "fd12:3456:789a::2/48", true},
		{"the whole CGNAT range", "100.100.0.2/10", "fd12:3456:789a::2/48", true},
		{"IPv4 outside CGNAT", "10.0.0.2/8", "fd12:3456:789a::2/48", false},
		{"IPv4 network wider than CGNAT", "100.100.0.2/9", "fd12:3456:789a::2/48", false},
		{"IPv4 length above 32", "100.100.0.2/33", "fd12:3456:789a::2/48", false},
		{"IPv4 /32 network: the address is the network's own", "100.100.0.2/32", "fd12:3456:789a::2/48", false},
		{"IPv4 address is the network's own", "100.100.0.0/16", "fd12:3456:789a::2/48", false},
		{"IPv4 address is CGNAT's own", "100.64.0.0/10", "fd12:3456:789a::2/48", false},
		{"IPv6 address is the network's own", "100.100.0.2/16", "fd12:3456:789a::/48", false},
		{"IPv4 field holds IPv6", "fd12:3456:789a::2/48", "fd12:3456:789a::2/48", false},
		{"IPv6 outside ULA", "100.100.0.2/16", "2001:db8::2/48", false},
		{"IPv6 network not a /48", "100.100.0.2/16", "fd12:3456:789a::2/64", false},
		{"IPv6 field holds IPv4", "100.100.0.2/16", "100.100.0.2/16", false},
		{"IPv6 field holds IPv4-mapped IPv6", "100.100.0.2/16", "::ffff:100.100.0.2/112", false},
		{"no IPv4 address", "", "fd12:3456:789a::2/48", false},
		{"no IPv6 address", "100.100.0.2/16", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pb := sectionToProto(&device, &h)
			pb.Node.AddressV4, pb.Node.AddressV6 = tt.v4, tt.v6
			s, err := sectionFromProto(pb)
			if err == nil {
				err = s.wellFormed()
			}
			if (err == nil) != tt.ok {
				t.Fatalf("err = %v, want ok %v", err, tt.ok)
			}
		})
	}

	// The builder holds the address and the network apart: an address
	// outside the network it is given is refused, not silently re-masked.
	outside := device
	outside.Node.IPv4 = netip.MustParseAddr("100.101.0.2")
	if err := outside.wellFormed(); err == nil {
		t.Error("an IPv4 address outside its network passes")
	}
	outside = device
	outside.Node.IPv6 = netip.MustParseAddr("fd12:3456:789b::2")
	if err := outside.wellFormed(); err == nil {
		t.Error("an IPv6 address outside its network passes")
	}
}

// TestRoutesNeedRelay: relaying is explicit. A reader refuses a section
// with routes whose node has relay off.
func TestRoutesNeedRelay(t *testing.T) {
	f := newFixture(t, 2, 1) // 0 entry (relays), 1 exit, 2 device
	h := Header{SpaceID: f.contents.SpaceID, Version: 1}
	entry := f.contents.Recipients[0].Section
	if len(entry.Routes) == 0 || !entry.Node.Relay {
		t.Fatal("the fixture's entry doesn't relay")
	}
	read := func(pb *netmapv1.Section) (Section, error) {
		s, err := sectionFromProto(pb)
		if err == nil {
			err = s.wellFormed()
		}
		return s, err
	}

	pb := sectionToProto(&entry, &h)
	if got, err := read(pb); err != nil || !got.Node.Relay {
		t.Fatalf("control: relay %v, err %v", got.Node.Relay, err)
	}
	pb.Node.Relay = nil
	if _, err := read(pb); err == nil {
		t.Error("a section with routes and no relay is accepted")
	}
	pb.Routes = nil
	if got, err := read(pb); err != nil || got.Node.Relay {
		t.Errorf("a node with no relay and no routes: relay %v, err %v", got.Node.Relay, err)
	}

	// Build refuses what a reader would.
	f.contents.Recipients[0].Section.Node.Relay = false
	if _, err := Build(f.signing, f.contents); err == nil {
		t.Error("Build wrote routes for a node without relay")
	}
	f.contents.Recipients[0].Section.Node.Relay = true
	f.contents.Recipients[2].Section.Node.Relay = true
	if _, err := Build(f.signing, f.contents); err != nil {
		t.Errorf("relay on a node with tunnel on: %v", err)
	}
}

func TestTheTelemetryKeyIsForNodesThatServe(t *testing.T) {
	f := newFixture(t, 2, 1) // 0 entry, 1 exit, 2 device
	h := Header{SpaceID: f.contents.SpaceID, Version: 1}
	key := GenerateNodeKey().Public()
	for i, ok := range []bool{true, true, false} {
		s := &f.contents.Recipients[i].Section
		s.TelemetryKey = key
		if _, err := Build(f.signing, f.contents); (err == nil) != ok {
			t.Errorf("recipient %d: %v", i, err)
		}
		pb := sectionToProto(s, &h)
		if got, err := sectionFromProto(pb); err != nil || got.TelemetryKey != key {
			t.Errorf("recipient %d reads %v, %v", i, got.TelemetryKey, err)
		}
		s.TelemetryKey = NodePublicKey{}
		if pb := sectionToProto(s, &h); len(pb.TelemetryPublicKey) != 0 {
			t.Errorf("recipient %d: no key is written as %v", i, pb.TelemetryPublicKey)
		}
	}
	s := f.contents.Recipients[0].Section
	for name, b := range map[string][]byte{"short": key[:31], "long": append(key[:], 1), "zeros": make([]byte, 32)} {
		pb := sectionToProto(&s, &h)
		pb.TelemetryPublicKey = b
		if _, err := sectionFromProto(pb); err == nil {
			t.Errorf("a key that is %s is accepted", name)
		}
	}
}
