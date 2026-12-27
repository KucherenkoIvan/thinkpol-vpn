package netmap

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/nacl/box"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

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
		{"listener host name", &entry, func(pb *netmapv1.Section) { pb.Node.Server.Listeners[0].Address = "localhost:4500" }},
		{"listener without host", &entry, func(pb *netmapv1.Section) { pb.Node.Server.Listeners[0].Address = ":4500" }},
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
// with routes whose node has no relay role, a server's included.
func TestRoutesNeedRelay(t *testing.T) {
	f := newFixture(t, 2, 1) // 0 entry (relays), 1 exit, 2 device
	h := Header{SpaceID: f.contents.SpaceID, Version: 1}
	entry := f.contents.Recipients[0].Section
	if len(entry.Routes) == 0 || !entry.Node.AllowRelay {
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
	if got, err := read(pb); err != nil || !got.Node.AllowRelay || got.Node.Kind != NodeServer {
		t.Fatalf("control: relay %v, kind %v, err %v", got.Node.AllowRelay, got.Node.Kind, err)
	}
	pb.Node.Server.Relay = nil
	if _, err := read(pb); err == nil {
		t.Error("a server's section with routes and no relay is accepted")
	}
	pb.Routes = nil
	if got, err := read(pb); err != nil || got.Node.AllowRelay {
		t.Errorf("a server with no relay and no routes: relay %v, err %v", got.Node.AllowRelay, err)
	}

	// A device can't relay at all: its section has no server settings.
	device := f.contents.Recipients[2].Section
	pb = sectionToProto(&device, &h)
	pb.Routes = []*netmapv1.Route{{Destination: pb.Peers[0].Id, NextHops: [][]byte{pb.Peers[0].Id}}}
	if _, err := read(pb); err == nil {
		t.Error("a device's section with routes is accepted")
	}

	// Build refuses what a reader would.
	f.contents.Recipients[0].Section.Node.AllowRelay = false
	if _, err := Build(f.signing, f.contents); err == nil {
		t.Error("Build wrote routes for a server without relay")
	}
	f.contents.Recipients[0].Section.Node.AllowRelay = true
	f.contents.Recipients[2].Section.Node.AllowRelay = true
	if _, err := Build(f.signing, f.contents); err == nil {
		t.Error("Build gave a device the relay role")
	}
}

// fieldNumbers walks a serialized message and calls visit with each
// field's number and, for a length-delimited field, its bytes.
func fieldNumbers(t *testing.T, b []byte, visit func(num protowire.Number, value []byte)) {
	t.Helper()
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			t.Fatalf("bad tag: %v", protowire.ParseError(n))
		}
		b = b[n:]
		var value []byte
		if typ == protowire.BytesType {
			value, n = protowire.ConsumeBytes(b)
		} else {
			n = protowire.ConsumeFieldValue(num, typ, b)
		}
		if n < 0 {
			t.Fatalf("field %d: %v", num, protowire.ParseError(n))
		}
		b = b[n:]
		visit(num, value)
	}
}

// openRaw opens the section sealed to key and returns its serialized
// Section, padding removed.
func openRaw(t *testing.T, m *Map, key NodePrivateKey) []byte {
	t.Helper()
	pub := key.Public()
	for _, s := range m.sections {
		if p, ok := box.OpenAnonymous(nil, s, (*[32]byte)(&pub), (*[32]byte)(&key)); ok {
			content, err := unpad(p)
			if err != nil {
				t.Fatal(err)
			}
			return content
		}
	}
	t.Fatal("no section for the key")
	return nil
}

// TestBuiltSectionsWriteNoReservedFields: the builder writes the r6
// fields and none of the numbers the revision reserved, on servers and
// devices alike.
func TestBuiltSectionsWriteNoReservedFields(t *testing.T) {
	f := newFixture(t, 3, 2) // 0, 1 entries (relay), 2 exit, 3 and 4 devices
	f.contents.Recipients[3].Section.Node.Name = "laptop"
	f.contents.Recipients[3].Section.SpaceName = "home"
	m := f.verify(t, f.build(t))

	reservedNode := map[protowire.Number]bool{2: true, 3: true, 4: true, 5: true, 6: true, 7: true, 8: true, 9: true, 10: true}
	for i, key := range f.keys {
		want := f.contents.Recipients[i].Section
		var nodeFields, serverFields, sectionFields []protowire.Number
		fieldNumbers(t, openRaw(t, m, key), func(num protowire.Number, value []byte) {
			sectionFields = append(sectionFields, num)
			switch num {
			case 14:
				t.Errorf("recipient %d: section writes reserved field 14 (space name)", i)
			case 5:
				fieldNumbers(t, value, func(num protowire.Number, value []byte) {
					nodeFields = append(nodeFields, num)
					if reservedNode[num] {
						t.Errorf("recipient %d: node writes reserved field %d", i, num)
					}
					if num == 13 {
						fieldNumbers(t, value, func(num protowire.Number, _ []byte) { serverFields = append(serverFields, num) })
					}
				})
			case 8:
				fieldNumbers(t, value, func(num protowire.Number, _ []byte) {
					if num == 2 {
						t.Errorf("recipient %d: inbound link writes reserved field 2 (peer kind)", i)
					}
				})
			}
		})
		has := slices.Contains[[]protowire.Number]
		if !has(nodeFields, 11) || !has(nodeFields, 12) {
			t.Errorf("recipient %d: node fields %v lack the addresses (11, 12)", i, nodeFields)
		}
		if server := want.Node.Kind == NodeServer; has(nodeFields, 13) != server {
			t.Errorf("recipient %d, a %v: server settings written %v", i, want.Node.Kind, has(nodeFields, 13))
		}
		for num, on := range map[protowire.Number]bool{1: want.Node.AllowIngress, 2: want.Node.AllowRelay, 3: want.Node.AllowEgress, 4: len(want.Node.Listeners) > 0} {
			if has(serverFields, num) != on {
				t.Errorf("recipient %d: server field %d written %v, want %v", i, num, has(serverFields, num), on)
			}
		}
		if named := want.Node.Name != ""; has(sectionFields, 15) != named {
			t.Errorf("recipient %d: dns written %v, want %v", i, has(sectionFields, 15), named)
		}
	}

	got, err := m.Open(f.keys[3])
	if err != nil || got.Node.Name != "laptop" || got.SpaceName != "home" {
		t.Errorf("names read back as %q, %q (err %v)", got.Node.Name, got.SpaceName, err)
	}
}

// TestBuiltSectionsAreReader2: every built section is marked reader 2, so
// a reader-1 node (which refuses a section needing a newer reader) refuses
// the map rather than misread it as a node with no addresses or roles.
func TestBuiltSectionsAreReader2(t *testing.T) {
	f := newFixture(t, 2, 2)
	m := f.verify(t, f.build(t))
	for i, key := range f.keys {
		if needs, err := scanVarint(openRaw(t, m, key), 1); err != nil || needs != 2 {
			t.Errorf("recipient %d: section marked reader %d (err %v), want 2", i, needs, err)
		}
		if s, err := m.Open(key); err != nil || s.MinReader != 2 {
			t.Errorf("recipient %d: reader %d, err %v; want reader 2", i, s.MinReader, err)
		}
	}
}

// TestALinkByTheEgressInterfaceNeedsReader3: a server that doesn't know the field would
// dial by its uplink, so it must refuse the section. The others' stay as they are.
func TestALinkByTheEgressInterfaceNeedsReader3(t *testing.T) {
	f := newFixture(t, 2, 1)
	f.contents.Recipients[0].Section.Links[0].Endpoints[0].ByEgressInterface = true
	m := f.verify(t, f.build(t))
	for i, want := range []uint32{3, 2, 2} {
		s, err := m.Open(f.keys[i])
		if err != nil || s.MinReader != want {
			t.Errorf("recipient %d: reader %d, err %v; want reader %d", i, s.MinReader, err, want)
		}
		if i == 0 && !s.Links[0].Endpoints[0].ByEgressInterface {
			t.Error("the endpoint lost its way out")
		}
	}
}

// TestReaderRefusesReaderOneSections: a section from a reader-1 builder is
// refused as unsupported, never parsed with this layout (where its fields
// would be unknown and the node would read as one with no addresses or
// roles).
func TestReaderRefusesReaderOneSections(t *testing.T) {
	f := newFixture(t, 1, 1)
	env := f.build(t)
	key := f.keys[1]
	h := f.verify(t, env).Header()
	device := f.contents.Recipients[1].Section

	// A reader-1 device section, field by field as that builder laid it
	// out: kind 2 (device), ipv4 3, ipv6 4, ipv4_network 5, ipv6_network 6.
	var node []byte
	node = protowire.AppendBytes(protowire.AppendTag(node, 1, protowire.BytesType), device.Node.ID[:])
	node = protowire.AppendVarint(protowire.AppendTag(node, 2, protowire.VarintType), 2)
	for num, v := range []string{"", "", "", device.Node.IPv4.String(), device.Node.IPv6.String(), device.Node.IPv4Network.String(), device.Node.IPv6Network.String()} {
		if v != "" {
			node = protowire.AppendString(protowire.AppendTag(node, protowire.Number(num), protowire.BytesType), v)
		}
	}
	var old []byte
	old = protowire.AppendVarint(protowire.AppendTag(old, 1, protowire.VarintType), 1)
	old = protowire.AppendBytes(protowire.AppendTag(old, 2, protowire.BytesType), h.SpaceID[:])
	old = protowire.AppendVarint(protowire.AppendTag(old, 4, protowire.VarintType), h.Version)
	old = protowire.AppendBytes(protowire.AppendTag(old, 5, protowire.BytesType), node)

	newMarkedOne := sectionToProto(&device, &h)
	newMarkedOne.MinReader = 1
	for name, plain := range map[string][]byte{
		"the reader-1 layout":         old,
		"this layout marked reader 1": marshal(t, newMarkedOne),
	} {
		t.Run(name, func(t *testing.T) {
			m := f.replaceSections(t, env, key, seal(t, key.Public(), pad(plain, minSectionSize)))
			_, err := m.Open(key)
			if !errors.Is(err, ErrUnsupportedFormat) || !strings.Contains(err.Error(), "reader-1 builder") {
				t.Errorf("err = %v, want ErrUnsupportedFormat naming a reader-1 builder", err)
			}
		})
	}
}

// TestBareServerReadsBackAsServer: a server with no roles and no listeners
// is written as empty server settings, which a reader takes as a server
// hidden from devices, not as a device.
func TestBareServerReadsBackAsServer(t *testing.T) {
	f := newFixture(t, 2, 1) // 0 entry, 1 exit, 2 device
	h := Header{SpaceID: f.contents.SpaceID, Version: 1}
	bare := f.contents.Recipients[1].Section
	bare.Node.AllowEgress, bare.Node.Listeners, bare.Peers = false, nil, nil
	if bare.Node.AllowIngress || bare.Node.AllowRelay || len(bare.Routes) > 0 {
		t.Fatal("the fixture's exit has other roles")
	}

	var back netmapv1.Section
	if err := proto.Unmarshal(marshal(t, sectionToProto(&bare, &h)), &back); err != nil {
		t.Fatal(err)
	}
	got, err := sectionFromProto(&back)
	if err == nil {
		err = got.wellFormed()
	}
	if err != nil || got.Node.Kind != NodeServer || !got.Node.HiddenFromDevices() ||
		got.Node.AllowIngress || got.Node.AllowRelay || got.Node.AllowEgress || len(got.Node.Listeners) > 0 {
		t.Fatalf("read back as %+v, err %v; want a server with no roles", got.Node, err)
	}
}

// TestEncodingADeviceWithServerSettingsPanics: Build refuses a device with
// roles or listeners, so one reaching the encoder is a bug, not settings
// to drop.
func TestEncodingADeviceWithServerSettingsPanics(t *testing.T) {
	f := newFixture(t, 1, 1)
	h := Header{SpaceID: f.contents.SpaceID, Version: 1}
	for name, set := range map[string]func(n *NodeSettings){
		"ingress":  func(n *NodeSettings) { n.AllowIngress = true },
		"relay":    func(n *NodeSettings) { n.AllowRelay = true },
		"egress":   func(n *NodeSettings) { n.AllowEgress = true },
		"listener": func(n *NodeSettings) { n.Listeners = f.contents.Recipients[0].Section.Node.Listeners },
	} {
		t.Run(name, func(t *testing.T) {
			device := f.contents.Recipients[1].Section
			set(&device.Node)
			defer func() {
				if recover() == nil {
					t.Error("encoded without a panic")
				}
			}()
			sectionToProto(&device, &h)
		})
	}
}
