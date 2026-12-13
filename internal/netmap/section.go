package netmap

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/shaping"
	netmapv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/netmap/v1"
)

// SectionReader is the section reader this package implements. Build marks
// every section with the lowest reader that understands it, and Open
// refuses sections that need a newer one. Raise it, and mark the sections
// that use a new field, when older nodes must not silently ignore the
// field. A node that refuses its section keeps its last map and stops
// taking newer ones (revocations included), so a field whose absence fails
// open (a node admitting what it shouldn't) is better kept out of the map
// by Build than left to newer readers: ingress is (devices' links to a
// server with ingress off are never written).
const SectionReader = 2

// MinSectionReader is the oldest section this package reads. Reader 2 is
// the configuration revision's section (r6): addresses with their
// network's length, a server's roles and listeners under node.server,
// names under Section.dns, and reader 1's field numbers reserved. The two
// layouts don't overlap, so neither side reads the other's sections: a
// reader-1 node refuses a reader-2 section (it needs a newer reader), and
// this package refuses a reader-1 section (from an older builder) rather
// than read it as a node with no addresses or roles
// (docs/design/config-revision.md).
const MinSectionReader = 2

// Section is one node's need-to-know part of the map: its own settings and
// the nodes it talks to, every one known by an opaque id. New needs (rules,
// guest spaces, telemetry) are new fields here and in the schema.
type Section struct {
	// MinReader is the reader level the section was marked with, as Open
	// read it (for inspection). Build ignores it: it marks every section
	// itself.
	MinReader uint32

	Node NodeSettings
	// Peers are end-to-end WireGuard peers.
	Peers []Peer
	// Links are adjacent nodes this node dials.
	Links []Link
	// Inbound are adjacent nodes allowed to connect to this node's listeners
	// (inbound_allowlist on the wire).
	Inbound []InboundLink
	// Routes are the forwarding table for relayed packets.
	Routes []Route
	// Blobs are the blobs this node uses, named; each is in the header.
	Blobs []BlobRef
	// Rules are the space's default routing rules, in order: the first
	// that matches a destination decides it. A device may override them
	// locally (dataplane/rules). routing_rules on the wire.
	Rules []Rule
	// Chains are the chains rules send traffic through.
	Chains []Chain
	// Presets are what a device's rule presets are built from
	// (device_presets on the wire).
	Presets RulePresets
	// SpaceName is the zone of the space's overlay names,
	// `<node>.<space>.internal`, dns.space_name on the wire. Names are in
	// devices' sections only (a server's holds no member names); empty: no
	// overlay names.
	SpaceName string
}

// NodeKind is what a node is: a server (a VPS, whose roles are its
// settings: ingress, relay, egress) or a device.
type NodeKind uint8

const (
	NodeServer NodeKind = iota + 1
	NodeDevice
)

func (k NodeKind) known() bool { return k == NodeServer || k == NodeDevice }

func (k NodeKind) String() string {
	switch k {
	case NodeServer:
		return "server"
	case NodeDevice:
		return "device"
	}
	return "NodeKind(" + strconv.Itoa(int(k)) + ")"
}

// NodeSettings are the recipient node's own settings.
type NodeSettings struct {
	ID NodeID
	// Kind is not on the wire: a node is a server exactly when its section
	// has server settings.
	Kind NodeKind
	// The node's overlay addresses. On the wire each is one field with its
	// network's length, address_v4 `100.64.0.7/10` and address_v6.
	IPv4, IPv6 netip.Addr
	// The space's overlay ranges: inside 100.64.0.0/10, and a ULA /48. Not
	// on the wire: the masked network of address_v4 and address_v6.
	IPv4Network, IPv6Network netip.Prefix
	// Listeners are the transports this node listens on, server.listeners
	// on the wire (a server's only).
	Listeners []Listener
	// AllowIngress lets devices connect to this server, so it can start a
	// chain. With it off, Build keeps every link between it and devices out
	// of the map, its address out of devices' sections, and the node itself
	// accepts only other servers' inbound links (AcceptsInbound).
	// AllowEgress lets internet traffic leave the space from this server,
	// so it can end a chain. AllowRelay lets it forward other nodes'
	// packets, so it can sit inside a path: only a relay has routes. All
	// three are server settings, off by default; on the wire, the presence
	// of server.ingress, server.egress and server.relay.
	AllowIngress, AllowEgress, AllowRelay bool
	// Name is the node's own name in its space's zone, a DNS label;
	// devices' sections only. dns.hostname on the wire.
	Name string
}

// AcceptsInbound reports whether a node with these settings accepts the
// inbound link in: a server with ingress off accepts only other servers,
// whatever its section lists (Build never lists devices there; readers
// check anyway, and a guest space's map is not the node owner's to trust).
// Devices have no ingress setting.
func (n *NodeSettings) AcceptsInbound(in InboundLink) bool {
	return !n.HiddenFromDevices() || in.PeerKind == NodeServer
}

// HiddenFromDevices reports whether the server is kept out of devices'
// reach: a server with ingress off has no links with devices, whichever
// of them dials, and devices' sections hold no address of it.
func (n *NodeSettings) HiddenFromDevices() bool {
	return n.Kind == NodeServer && !n.AllowIngress
}

// MayLink reports whether a link between the two may be in the map: none
// may, between a device and a server hidden from devices, whichever of
// them dials.
func MayLink(a, b *NodeSettings) bool {
	return (a.Kind != NodeDevice || !b.HiddenFromDevices()) &&
		(b.Kind != NodeDevice || !a.HiddenFromDevices())
}

// Listener is a transport a node listens on.
type Listener struct {
	Transport string
	// Address is the IP and port to bind; an unspecified IP (0.0.0.0, ::)
	// binds every address of its family.
	Address netip.AddrPort
	// Settings are transport-owned (camouflage target, certificate source),
	// encoded by the transport.
	Settings []byte
}

// Peer is an end-to-end WireGuard peer.
type Peer struct {
	ID           NodeID
	WireGuardKey WireGuardKey
	// Addresses are the peer's overlay addresses.
	Addresses []netip.Addr
	// Paths are the candidate paths to the peer in priority order, which is
	// the order failover follows.
	Paths []Path
	// Name is the peer's name in the space's zone, a DNS label; devices'
	// sections only, so a node is named only to the devices that have it
	// as a peer.
	Name string
}

// Path is a candidate way to reach a peer, named by its first hop: an
// adjacent node, or the peer itself for a direct link. Relays route the
// rest of the way by destination; no node holds a whole path.
type Path struct {
	FirstHop NodeID
}

// Link is an adjacent node this node dials.
type Link struct {
	Peer NodeID
	// Endpoints are the ways to reach the peer, in priority order.
	Endpoints []Endpoint
}

// Endpoint is one way to reach an adjacent node.
type Endpoint struct {
	Transport string
	// Address is the IP and port to dial. Never a host name: the controller
	// resolves names, so nodes never ask DNS at dial time, past the tunnel.
	Address netip.AddrPort
	// Credential is the transport-specific credential for this link.
	Credential []byte
	// Settings are transport-owned (certificate pin, SNI, WebSocket path),
	// encoded by the transport.
	Settings []byte
	// Shaping is how this node shapes what it sends on the link, an
	// encoded thinkpol.transport.v1.Shaping (empty for none) that the
	// data-plane engine decodes.
	Shaping []byte
	// LinkMTU is the MTU of the network under the link, IP header
	// included, when the map knows it; 0 for the transport's default.
	LinkMTU uint32
}

// InboundLink lets an adjacent node connect to this node's listener for a
// transport.
type InboundLink struct {
	Peer NodeID
	// PeerKind is the presence of peer_server on the wire.
	PeerKind NodeKind
	// Transport names the listener.
	Transport string
	// Credential is the transport's verifier for the peer's credential: a
	// hash or public key where the transport allows, so a seized node can't
	// impersonate its peers; for a symmetric transport, the shared secret.
	Credential []byte
	// Settings are transport-owned settings for this link, encoded by the
	// transport.
	Settings []byte
	// Shaping is how this node shapes what it sends on the link, as on an
	// Endpoint.
	Shaping []byte
	// LinkMTU is the MTU of the network under the link, as on an Endpoint.
	LinkMTU uint32
}

// Route sends relayed packets for Destination to an adjacent next hop.
type Route struct {
	Destination NodeID
	// NextHops are adjacent nodes in priority order; several for a hop group
	// in the middle of a chain. A next hop equal to Destination delivers
	// directly.
	NextHops []NodeID
}

const (
	maxTransportName = 32
	maxCredential    = 1024
	maxSettings      = 4096
)

// CGNAT and ULA are the ranges a space's overlay networks live in: an
// IPv4 prefix inside CGNAT (RFC 6598), and an IPv6 /48 inside the ULA
// range (RFC 4193, locally assigned).
var (
	CGNAT = netip.MustParsePrefix("100.64.0.0/10")
	ULA   = netip.MustParsePrefix("fd00::/8")
)

// IsOverlayIPv4 reports whether p can be a space's overlay IPv4 network:
// a masked IPv4 prefix inside CGNAT, itself included.
func IsOverlayIPv4(p netip.Prefix) bool {
	return p.IsValid() && p.Addr().Is4() && p == p.Masked() &&
		CGNAT.Contains(p.Addr()) && p.Bits() >= CGNAT.Bits()
}

// IsOverlayIPv6 reports whether p can be a space's overlay IPv6 network:
// a masked IPv6 /48 inside the ULA range.
func IsOverlayIPv6(p netip.Prefix) bool {
	return p.IsValid() && p.Addr().Is6() && !p.Addr().Is4In6() && p == p.Masked() &&
		ULA.Contains(p.Addr()) && p.Bits() == 48
}

// wellFormed is what every reader checks: a section a node can use without
// tripping over itself or acting outside the space. Ids are set, nothing
// names the node itself where it can't, keyed lists have no repeated keys,
// the node's addresses are host addresses of an overlay network, and only
// a relay has routes. Lengths and canonical encodings are checked when
// decoding. Policy is Build's (see validate).
func (s *Section) wellFormed() error {
	if s.Node.ID.IsZero() {
		return errors.New("node id is zero")
	}
	if err := s.Node.addressesWellFormed(); err != nil {
		return err
	}
	// Relaying is explicit: a node never forwards for others unless its
	// section says it may, whatever routes it carries.
	if len(s.Routes) > 0 && !s.Node.AllowRelay {
		return errors.New("routes on a node that doesn't relay")
	}
	if err := s.peersWellFormed(); err != nil {
		return err
	}
	if err := s.linksWellFormed(); err != nil {
		return err
	}
	if err := s.inboundWellFormed(); err != nil {
		return err
	}
	if err := s.routesWellFormed(); err != nil {
		return err
	}
	if err := s.rulesWellFormed(); err != nil {
		return err
	}
	return blobsWellFormed(s.Blobs)
}

// addressesWellFormed checks the node's overlay addresses: each a host
// address of the space's overlay network, which is a masked prefix of the
// overlay ranges. A section read off the wire can't hold an address
// outside its network (the network is the address masked); Build's
// contents can, and are refused here. The network's own address is no
// host's, as the builder's spec has it, so a /32 network has none.
func (n *NodeSettings) addressesWellFormed() error {
	if !IsOverlayIPv4(n.IPv4Network) {
		return fmt.Errorf("IPv4 network %v is not a prefix inside %v", n.IPv4Network, CGNAT)
	}
	if !IsOverlayIPv6(n.IPv6Network) {
		return fmt.Errorf("IPv6 network %v is not a /48 inside %v", n.IPv6Network, ULA)
	}
	if !n.IPv4Network.Contains(n.IPv4) || !n.IPv6Network.Contains(n.IPv6) {
		return fmt.Errorf("node addresses %v, %v are outside the overlay networks", n.IPv4, n.IPv6)
	}
	if n.IPv4 == n.IPv4Network.Addr() || n.IPv6 == n.IPv6Network.Addr() {
		return fmt.Errorf("node addresses %v, %v: a network's own address is no host's", n.IPv4, n.IPv6)
	}
	return nil
}

// otherNode checks that id, named by what, is set and isn't the section's
// own node.
func (s *Section) otherNode(what string, id NodeID) error {
	if id.IsZero() {
		return fmt.Errorf("%s: node id is zero", what)
	}
	if id == s.Node.ID {
		return fmt.Errorf("%s: names the node itself", what)
	}
	return nil
}

// peersWellFormed checks that peers and their paths' first hops name other
// nodes, and that no peer is listed twice.
func (s *Section) peersWellFormed() error {
	peers := make(map[NodeID]bool, len(s.Peers))
	for _, p := range s.Peers {
		if err := s.otherNode("peer", p.ID); err != nil {
			return err
		}
		if peers[p.ID] {
			return fmt.Errorf("peer %v listed twice", p.ID)
		}
		peers[p.ID] = true
		for _, path := range p.Paths {
			if err := s.otherNode("path", path.FirstHop); err != nil {
				return fmt.Errorf("peer %v: %w", p.ID, err)
			}
		}
	}
	return nil
}

// linksWellFormed checks that links name other nodes, at most one link
// each.
func (s *Section) linksWellFormed() error {
	links := make(map[NodeID]bool, len(s.Links))
	for _, l := range s.Links {
		if err := s.otherNode("link", l.Peer); err != nil {
			return err
		}
		if links[l.Peer] {
			return fmt.Errorf("link to %v listed twice", l.Peer)
		}
		links[l.Peer] = true
	}
	return nil
}

// inboundWellFormed checks that inbound links come from other nodes, at
// most one per peer and transport.
func (s *Section) inboundWellFormed() error {
	type inboundKey struct {
		peer      NodeID
		transport string
	}
	inbound := make(map[inboundKey]bool, len(s.Inbound))
	for _, in := range s.Inbound {
		if err := s.otherNode("inbound link", in.Peer); err != nil {
			return err
		}
		k := inboundKey{in.Peer, in.Transport}
		if inbound[k] {
			return fmt.Errorf("inbound link from %v over %q listed twice", in.Peer, in.Transport)
		}
		inbound[k] = true
	}
	return nil
}

// routesWellFormed checks that routes and their next hops name other
// nodes, with no destination or next hop of a route listed twice.
func (s *Section) routesWellFormed() error {
	routes := make(map[NodeID]bool, len(s.Routes))
	for _, r := range s.Routes {
		if err := s.otherNode("route", r.Destination); err != nil {
			return err
		}
		if routes[r.Destination] {
			return fmt.Errorf("route to %v listed twice", r.Destination)
		}
		routes[r.Destination] = true
		hops := make(map[NodeID]bool, len(r.NextHops))
		for _, h := range r.NextHops {
			if err := s.otherNode("next hop", h); err != nil {
				return fmt.Errorf("route to %v: %w", r.Destination, err)
			}
			if hops[h] {
				return fmt.Errorf("route to %v: next hop %v listed twice", r.Destination, h)
			}
			hops[h] = true
		}
	}
	return nil
}

func blobsWellFormed(blobs []BlobRef) error {
	seen := make(map[[32]byte]bool, len(blobs))
	for _, b := range blobs {
		if b.SHA256 == ([32]byte{}) || seen[b.SHA256] {
			return fmt.Errorf("blob %x zero or repeated", b.SHA256)
		}
		if b.Size == 0 {
			return fmt.Errorf("blob %x of size 0", b.SHA256)
		}
		seen[b.SHA256] = true
	}
	return nil
}

// validate is Build's check: well-formed, plus the policy and consistency a
// map builder must keep. Readers don't repeat it, so it can tighten without
// breaking maps already out there.
func (s *Section) validate(headerBlobs []BlobRef) error {
	if err := s.wellFormed(); err != nil {
		return err
	}
	if err := s.validateNode(); err != nil {
		return err
	}
	adjacent, err := s.validateLinks()
	if err != nil {
		return err
	}
	if err := s.validatePeers(adjacent); err != nil {
		return err
	}
	if err := s.validateRoutes(adjacent); err != nil {
		return err
	}
	if err := s.validateBlobs(headerBlobs); err != nil {
		return err
	}
	if err := s.validateNames(); err != nil {
		return err
	}
	return s.validateRules()
}

// transportAddr identifies a listener or an endpoint by transport and
// address: the same pair twice is refused.
type transportAddr struct {
	transport string
	address   netip.AddrPort
}

// validateNode checks the node's own settings beyond wellFormed: its
// kind's settings and its listeners.
func (s *Section) validateNode() error {
	n := &s.Node
	if !n.Kind.known() {
		return fmt.Errorf("node kind %v", n.Kind)
	}
	if n.Kind != NodeServer && (n.AllowIngress || n.AllowEgress || n.AllowRelay) {
		return errors.New("ingress, relay and egress are server settings")
	}
	// Devices don't listen until direct paths between devices exist: a
	// device's listener would take links the ingress rules don't cover.
	if n.Kind == NodeDevice && len(n.Listeners) > 0 {
		return errors.New("a device has no listeners")
	}

	listeners := make(map[transportAddr]bool, len(n.Listeners))
	for _, l := range n.Listeners {
		if err := checkTransport(l.Transport); err != nil {
			return fmt.Errorf("listener: %w", err)
		}
		if err := checkAddrPort(l.Address); err != nil {
			return fmt.Errorf("listener: %w", err)
		}
		if err := checkSettings(l.Settings); err != nil {
			return fmt.Errorf("listener: %w", err)
		}
		k := transportAddr{l.Transport, l.Address}
		if listeners[k] {
			return fmt.Errorf("listener %s %s listed twice", l.Transport, l.Address)
		}
		listeners[k] = true
	}
	return nil
}

// validateLinks checks the node's links and inbound links, and returns
// the set of adjacent nodes the two name together.
func (s *Section) validateLinks() (map[NodeID]bool, error) {
	n := &s.Node
	adjacent := make(map[NodeID]bool, len(s.Links)+len(s.Inbound))
	for _, l := range s.Links {
		adjacent[l.Peer] = true
		if len(l.Endpoints) == 0 {
			return nil, fmt.Errorf("link to %v: no endpoints", l.Peer)
		}
		endpoints := make(map[transportAddr]bool, len(l.Endpoints))
		for _, e := range l.Endpoints {
			if err := checkTransport(e.Transport); err != nil {
				return nil, fmt.Errorf("link to %v: %w", l.Peer, err)
			}
			if err := checkAddrPort(e.Address); err != nil {
				return nil, fmt.Errorf("link to %v: %w", l.Peer, err)
			}
			if e.Address.Addr().IsUnspecified() {
				return nil, fmt.Errorf("link to %v: endpoint %v has no address to dial", l.Peer, e.Address)
			}
			if err := checkCredential(e.Credential); err != nil {
				return nil, fmt.Errorf("link to %v: %w", l.Peer, err)
			}
			if err := checkSettings(e.Settings, e.Shaping); err != nil {
				return nil, fmt.Errorf("link to %v: %w", l.Peer, err)
			}
			k := transportAddr{e.Transport, e.Address}
			if endpoints[k] {
				return nil, fmt.Errorf("link to %v: endpoint %s %s listed twice", l.Peer, e.Transport, e.Address)
			}
			endpoints[k] = true
		}
	}
	// A listener maps a credential to a peer; two peers with one credential
	// on one transport would be indistinguishable.
	type transportCredential struct{ transport, credential string }
	credentials := make(map[transportCredential]bool, len(s.Inbound))
	for _, in := range s.Inbound {
		adjacent[in.Peer] = true
		if !in.PeerKind.known() {
			return nil, fmt.Errorf("inbound link from %v: peer kind %v", in.Peer, in.PeerKind)
		}
		if !n.AcceptsInbound(in) {
			return nil, fmt.Errorf("inbound link from %v: a %v's, on a server with ingress off", in.Peer, in.PeerKind)
		}
		if err := checkTransport(in.Transport); err != nil {
			return nil, fmt.Errorf("inbound link from %v: %w", in.Peer, err)
		}
		if err := checkCredential(in.Credential); err != nil {
			return nil, fmt.Errorf("inbound link from %v: %w", in.Peer, err)
		}
		if err := checkSettings(in.Settings, in.Shaping); err != nil {
			return nil, fmt.Errorf("inbound link from %v: %w", in.Peer, err)
		}
		k := transportCredential{in.Transport, string(in.Credential)}
		if credentials[k] {
			return nil, fmt.Errorf("inbound link from %v: credential shared with another peer on %s", in.Peer, in.Transport)
		}
		credentials[k] = true
	}
	return adjacent, nil
}

// validatePeers checks the peers: keys, overlay addresses of their own,
// and first hops that are adjacent.
func (s *Section) validatePeers(adjacent map[NodeID]bool) error {
	n := &s.Node
	inOverlay := func(a netip.Addr) bool { return n.IPv4Network.Contains(a) || n.IPv6Network.Contains(a) }
	addresses := map[netip.Addr]bool{n.IPv4: true, n.IPv6: true}
	for _, p := range s.Peers {
		if p.WireGuardKey.IsZero() {
			return fmt.Errorf("peer %v: WireGuard key is zero", p.ID)
		}
		if len(p.Addresses) == 0 {
			return fmt.Errorf("peer %v: no addresses", p.ID)
		}
		for _, a := range p.Addresses {
			if !inOverlay(a) {
				return fmt.Errorf("peer %v: address %v is outside the overlay networks", p.ID, a)
			}
			if addresses[a] {
				return fmt.Errorf("peer %v: address %v is taken", p.ID, a)
			}
			addresses[a] = true
		}
		if len(p.Paths) == 0 {
			return fmt.Errorf("peer %v: no paths", p.ID)
		}
		hops := make(map[NodeID]bool, len(p.Paths))
		for _, path := range p.Paths {
			if !adjacent[path.FirstHop] {
				return fmt.Errorf("peer %v: first hop %v is not adjacent", p.ID, path.FirstHop)
			}
			if hops[path.FirstHop] {
				return fmt.Errorf("peer %v: first hop %v listed twice", p.ID, path.FirstHop)
			}
			hops[path.FirstHop] = true
		}
	}
	return nil
}

// validateRoutes checks the forwarding table: every route has next hops,
// and they are adjacent.
func (s *Section) validateRoutes(adjacent map[NodeID]bool) error {
	for _, r := range s.Routes {
		if len(r.NextHops) == 0 {
			return fmt.Errorf("route to %v: no next hops", r.Destination)
		}
		for _, h := range r.NextHops {
			if !adjacent[h] {
				return fmt.Errorf("route to %v: next hop %v is not adjacent", r.Destination, h)
			}
		}
	}
	return nil
}

// validateBlobs checks the section's blobs against the header's: a
// section names only blobs the header carries, with their kind and size.
func (s *Section) validateBlobs(headerBlobs []BlobRef) error {
	available := make(map[[32]byte]BlobRef, len(headerBlobs))
	for _, b := range headerBlobs {
		available[b.SHA256] = b
	}
	for _, b := range s.Blobs {
		h, ok := available[b.SHA256]
		if !ok || h.Kind != b.Kind || h.Size != b.Size {
			return fmt.Errorf("blob %x is not in the header", b.SHA256)
		}
	}
	return nil
}

func checkTransport(name string) error {
	if name == "" || len(name) > maxTransportName {
		return fmt.Errorf("transport name %q", name)
	}
	for i, c := range name {
		if c >= 'a' && c <= 'z' || i > 0 && (c >= '0' && c <= '9' || c == '-') {
			continue
		}
		return fmt.Errorf("transport name %q", name)
	}
	return nil
}

// checkAddrPort is the builder's rule for addresses: an IP literal (no
// zone, no IPv4-mapped IPv6) and a non-zero port.
func checkAddrPort(a netip.AddrPort) error {
	ip := a.Addr()
	if !ip.IsValid() || ip.Zone() != "" || ip.Is4In6() || a.Port() == 0 {
		return fmt.Errorf("address %v is not an IP and a port", a)
	}
	return nil
}

func checkCredential(c []byte) error {
	if len(c) == 0 || len(c) > maxCredential {
		return fmt.Errorf("credential of %d bytes", len(c))
	}
	return nil
}

// checkSettings bounds transport-owned bytes: settings, and shaping where
// there is one. Shaping must also decode under internal/shaping's rules
// (the same the transport port applies), so the builder never publishes
// shaping that every node would refuse.
func checkSettings(settings []byte, shapingBytes ...[]byte) error {
	if len(settings) > maxSettings {
		return fmt.Errorf("transport settings of %d bytes", len(settings))
	}
	for _, b := range shapingBytes {
		if len(b) > maxSettings {
			return fmt.Errorf("shaping of %d bytes", len(b))
		}
		if len(b) == 0 {
			continue
		}
		if _, err := shaping.Decode(b); err != nil {
			return fmt.Errorf("shaping: %w", err)
		}
	}
	return nil
}

func sectionToProto(s *Section, h *Header) *netmapv1.Section {
	pb := &netmapv1.Section{
		MinReader:  SectionReader,
		SpaceId:    h.SpaceID[:],
		KeyEpoch:   h.KeyEpoch,
		MapVersion: h.Version,
		Node: &netmapv1.NodeSettings{
			Id:        idBytes(s.Node.ID),
			AddressV4: hostPrefixString(s.Node.IPv4, s.Node.IPv4Network),
			AddressV6: hostPrefixString(s.Node.IPv6, s.Node.IPv6Network),
			Server:    serverToProto(&s.Node),
		},
		Blobs: blobsToProto(s.Blobs),
	}
	if s.Node.Name != "" || s.SpaceName != "" {
		pb.Dns = &netmapv1.DNS{Hostname: s.Node.Name, SpaceName: s.SpaceName}
	}
	for _, p := range s.Peers {
		pp := &netmapv1.Peer{Id: idBytes(p.ID), WireguardPublicKey: p.WireGuardKey[:], Name: p.Name}
		for _, a := range p.Addresses {
			pp.Addresses = append(pp.Addresses, addrString(a))
		}
		for _, path := range p.Paths {
			pp.Paths = append(pp.Paths, &netmapv1.Path{FirstHop: idBytes(path.FirstHop)})
		}
		pb.Peers = append(pb.Peers, pp)
	}
	for _, l := range s.Links {
		pl := &netmapv1.Link{Peer: idBytes(l.Peer)}
		for _, e := range l.Endpoints {
			pl.Endpoints = append(pl.Endpoints, &netmapv1.Endpoint{
				Transport: e.Transport, Address: addrPortString(e.Address), Credential: e.Credential, Settings: e.Settings, Shaping: e.Shaping, LinkMtu: e.LinkMTU,
			})
		}
		pb.Links = append(pb.Links, pl)
	}
	for _, in := range s.Inbound {
		pb.InboundAllowlist = append(pb.InboundAllowlist, &netmapv1.InboundLink{
			Peer: idBytes(in.Peer), PeerServer: presence[netmapv1.PeerServer](in.PeerKind == NodeServer), Transport: in.Transport,
			Credential: in.Credential, Settings: in.Settings, Shaping: in.Shaping, LinkMtu: in.LinkMTU,
		})
	}
	for _, r := range s.Routes {
		pb.Routes = append(pb.Routes, &netmapv1.Route{Destination: idBytes(r.Destination), NextHops: idsBytes(r.NextHops)})
	}
	rulesToProto(s, pb)
	return pb
}

// serverToProto writes a server's roles and listeners; nil for a device,
// whose section then reads as a device's. A server with no roles and no
// listeners is still written, as empty server settings. A device with
// server settings never passed validate: writing it would drop them.
func serverToProto(n *NodeSettings) *netmapv1.ServerSettings {
	if n.Kind != NodeServer {
		if n.AllowIngress || n.AllowRelay || n.AllowEgress || len(n.Listeners) > 0 {
			panic("netmap: a device's section with server settings reached the encoder unvalidated")
		}
		return nil
	}
	pb := &netmapv1.ServerSettings{
		Ingress: presence[netmapv1.Ingress](n.AllowIngress),
		Relay:   presence[netmapv1.Relay](n.AllowRelay),
		Egress:  presence[netmapv1.Egress](n.AllowEgress),
	}
	for _, l := range n.Listeners {
		pb.Listeners = append(pb.Listeners, &netmapv1.Listener{Transport: l.Transport, Address: addrPortString(l.Address), Settings: l.Settings})
	}
	return pb
}

// presence is an empty marker message when on is set, nil otherwise: the
// map's on/off settings are message presence.
func presence[T any](on bool) *T {
	if !on {
		return nil
	}
	return new(T)
}

// sectionFromProto decodes strictly: every id and key has its exact length
// and every address its canonical text form, so a value has one encoding.
// Unknown fields are ignored, as everywhere in the map: new fields are
// added without a reader bump (doc.go "Format changes"), and a section
// whose fields a node must not ignore needs a newer reader. The caller
// checks wellFormed.
func sectionFromProto(pb *netmapv1.Section) (Section, error) {
	var s Section
	n := pb.GetNode()
	if n == nil {
		return s, errors.New("no node settings")
	}
	var err error
	if s.Node, err = nodeFromProto(n); err != nil {
		return s, err
	}
	s.Node.Name, s.SpaceName = pb.GetDns().GetHostname(), pb.GetDns().GetSpaceName()
	if s.Peers, err = peersFromProto(pb.GetPeers()); err != nil {
		return s, err
	}
	if s.Links, err = linksFromProto(pb.GetLinks()); err != nil {
		return s, err
	}
	if s.Inbound, err = inboundFromProto(pb.GetInboundAllowlist()); err != nil {
		return s, err
	}
	if s.Routes, err = routesFromProto(pb.GetRoutes()); err != nil {
		return s, err
	}
	if s.Blobs, err = blobsFromProto(pb.GetBlobs()); err != nil {
		return s, err
	}
	if err := rulesFromProto(pb, &s); err != nil {
		return s, err
	}
	return s, nil
}

// nodeFromProto decodes the node's own settings and listeners.
func nodeFromProto(n *netmapv1.NodeSettings) (NodeSettings, error) {
	var node NodeSettings
	var err error
	if node.ID, err = toArray[NodeID]("node id", n.GetId()); err != nil {
		return node, err
	}
	if node.IPv4, node.IPv4Network, err = parseHostPrefix(n.GetAddressV4()); err != nil {
		return node, err
	}
	if node.IPv6, node.IPv6Network, err = parseHostPrefix(n.GetAddressV6()); err != nil {
		return node, err
	}
	server := n.GetServer()
	if server == nil {
		node.Kind = NodeDevice
		return node, nil
	}
	node.Kind = NodeServer
	node.AllowIngress, node.AllowRelay, node.AllowEgress = server.GetIngress() != nil, server.GetRelay() != nil, server.GetEgress() != nil
	for _, l := range server.GetListeners() {
		addr, err := parseAddrPort(l.GetAddress())
		if err != nil {
			return node, fmt.Errorf("listener: %w", err)
		}
		node.Listeners = append(node.Listeners, Listener{Transport: l.GetTransport(), Address: addr, Settings: l.GetSettings()})
	}
	return node, nil
}

// peersFromProto decodes the peers with their addresses and paths.
func peersFromProto(pbs []*netmapv1.Peer) ([]Peer, error) {
	var peers []Peer
	var err error
	for _, pp := range pbs {
		p := Peer{Name: pp.GetName()}
		if p.ID, err = toArray[NodeID]("peer id", pp.GetId()); err != nil {
			return nil, err
		}
		if p.WireGuardKey, err = toArray[WireGuardKey]("WireGuard key", pp.GetWireguardPublicKey()); err != nil {
			return nil, err
		}
		for _, a := range pp.GetAddresses() {
			addr, err := parseAddr(a)
			if err != nil || !addr.IsValid() {
				return nil, fmt.Errorf("peer %v: address %q", p.ID, a)
			}
			p.Addresses = append(p.Addresses, addr)
		}
		for _, path := range pp.GetPaths() {
			hop, err := toArray[NodeID]("first hop", path.GetFirstHop())
			if err != nil {
				return nil, err
			}
			p.Paths = append(p.Paths, Path{FirstHop: hop})
		}
		peers = append(peers, p)
	}
	return peers, nil
}

// linksFromProto decodes the outbound links with their endpoints.
func linksFromProto(pbs []*netmapv1.Link) ([]Link, error) {
	var links []Link
	var err error
	for _, pl := range pbs {
		var l Link
		if l.Peer, err = toArray[NodeID]("link peer", pl.GetPeer()); err != nil {
			return nil, err
		}
		for _, e := range pl.GetEndpoints() {
			addr, err := parseAddrPort(e.GetAddress())
			if err != nil {
				return nil, fmt.Errorf("link to %v: %w", l.Peer, err)
			}
			l.Endpoints = append(l.Endpoints, Endpoint{
				Transport: e.GetTransport(), Address: addr, Credential: e.GetCredential(), Settings: e.GetSettings(), Shaping: e.GetShaping(),
				LinkMTU: e.GetLinkMtu(),
			})
		}
		links = append(links, l)
	}
	return links, nil
}

// inboundFromProto decodes the inbound links.
func inboundFromProto(pbs []*netmapv1.InboundLink) ([]InboundLink, error) {
	var inbound []InboundLink
	var err error
	for _, pin := range pbs {
		in := InboundLink{Transport: pin.GetTransport(), Credential: pin.GetCredential(), Settings: pin.GetSettings(), Shaping: pin.GetShaping(), LinkMTU: pin.GetLinkMtu()}
		if in.Peer, err = toArray[NodeID]("inbound peer", pin.GetPeer()); err != nil {
			return nil, err
		}
		in.PeerKind = NodeDevice
		if pin.GetPeerServer() != nil {
			in.PeerKind = NodeServer
		}
		inbound = append(inbound, in)
	}
	return inbound, nil
}

// routesFromProto decodes the routes.
func routesFromProto(pbs []*netmapv1.Route) ([]Route, error) {
	var routes []Route
	var err error
	for _, pr := range pbs {
		var r Route
		if r.Destination, err = toArray[NodeID]("route destination", pr.GetDestination()); err != nil {
			return nil, err
		}
		if r.NextHops, err = toIDs(pr.GetNextHops()); err != nil {
			return nil, err
		}
		routes = append(routes, r)
	}
	return routes, nil
}

func blobsToProto(blobs []BlobRef) []*netmapv1.BlobRef {
	var out []*netmapv1.BlobRef
	for _, b := range blobs {
		out = append(out, &netmapv1.BlobRef{Kind: netmapv1.BlobKind(b.Kind), Sha256: b.SHA256[:], Size: b.Size, Name: b.Name})
	}
	return out
}

func blobsFromProto(pbs []*netmapv1.BlobRef) ([]BlobRef, error) {
	var out []BlobRef
	for _, pb := range pbs {
		sum, err := toArray[[32]byte]("blob hash", pb.GetSha256())
		if err != nil {
			return nil, err
		}
		// An unknown blob kind is kept: relays cache blobs of any kind.
		out = append(out, BlobRef{Kind: BlobKind(min(uint32(pb.GetKind()), 255)), SHA256: sum, Size: pb.GetSize(), Name: pb.GetName()})
	}
	return out, nil
}

func idBytes(id NodeID) []byte { return id[:] }

func idsBytes(ids []NodeID) [][]byte {
	var out [][]byte
	for _, id := range ids {
		out = append(out, idBytes(id))
	}
	return out
}

func toArray[T ~[8]byte | ~[16]byte | ~[32]byte](what string, b []byte) (T, error) {
	var v T
	if len(b) != len(v) {
		return v, fmt.Errorf("%s of %d bytes, want %d", what, len(b), len(v))
	}
	return T(b), nil
}

func toIDs(bs [][]byte) ([]NodeID, error) {
	var out []NodeID
	for _, b := range bs {
		id, err := toArray[NodeID]("node id", b)
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

// An invalid address or prefix is encoded as the empty string and decodes
// back to the zero value; Build's policy rejects it where it is required.
func addrString(a netip.Addr) string {
	if !a.IsValid() {
		return ""
	}
	return a.String()
}

func prefixString(p netip.Prefix) string {
	if !p.IsValid() {
		return ""
	}
	return p.String()
}

// hostPrefixString writes an address with its network's length,
// `100.64.0.7/10`.
func hostPrefixString(a netip.Addr, network netip.Prefix) string {
	if !a.IsValid() || !network.IsValid() {
		return ""
	}
	return netip.PrefixFrom(a, network.Bits()).String()
}

func parseAddr(s string) (netip.Addr, error) {
	if s == "" {
		return netip.Addr{}, nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil || a.String() != s || a.Zone() != "" {
		return netip.Addr{}, fmt.Errorf("address %q is not in canonical form", s)
	}
	return a, nil
}

func addrPortString(a netip.AddrPort) string {
	if !a.IsValid() {
		return ""
	}
	return a.String()
}

// parseAddrPort accepts only ip:port in canonical text form, so a host name
// can't reach a node through its map.
func parseAddrPort(s string) (netip.AddrPort, error) {
	if s == "" {
		return netip.AddrPort{}, nil
	}
	a, err := netip.ParseAddrPort(s)
	if err != nil || a.String() != s || a.Addr().Zone() != "" {
		return netip.AddrPort{}, fmt.Errorf("address %q is not an IP and port in canonical form", s)
	}
	return a, nil
}

func parsePrefix(s string) (netip.Prefix, error) {
	if s == "" {
		return netip.Prefix{}, nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil || p.String() != s {
		return netip.Prefix{}, fmt.Errorf("prefix %q is not in canonical form", s)
	}
	return p, nil
}

// parseHostPrefix reads an address with its network's length, in canonical
// text form, as the address and its masked network.
func parseHostPrefix(s string) (netip.Addr, netip.Prefix, error) {
	if s == "" {
		return netip.Addr{}, netip.Prefix{}, nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil || p.String() != s {
		return netip.Addr{}, netip.Prefix{}, fmt.Errorf("address %q is not an address and length in canonical form", s)
	}
	return p.Addr(), p.Masked(), nil
}
