package netmap

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/shaping"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	netmapv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/netmap/v1"
)

// Raise it, and mark the sections that use a new field, when older nodes must
// not silently ignore the field. A node that refuses its section keeps its last
// map and stops taking newer ones (revocations included), so a field whose
// absence fails open is better kept out of the map by Build, as ingress is.

// SectionReader is the number of the section reader in this package. [Map.Open] refuses a
// section that needs a higher one, with [ErrUnsupportedFormat].
const SectionReader = 1

// Section is the part of the map for one node: what it needs to know, and nothing of the rest
// of the space.
type Section struct {
	// MinReader is the reader that the section needs. [Map.Open] sets it; [Build] ignores it.
	MinReader uint32

	Node NodeSettings
	// Peers are the nodes that this one exchanges encrypted traffic with, over whatever nodes
	// lie between.
	Peers []Peer
	// Links are the neighbors that this node connects to, and Inbound those that connect to it.
	Links   []Link
	Inbound []InboundLink
	// Places are for machines that aren't in the space yet, on a node with ingress on.
	Places []Place
	// Routes say where to pass on the traffic of others, on a node with relay on.
	Routes []Route
	// Blobs are the lists that Rules and Presets name. Each is in the header too.
	Blobs []BlobRef
	// Rules say which internet traffic goes where, in order: the first that matches decides,
	// and the last must match all. Like Chains and Presets they are for a node with tunnel on.
	// Its user may pick another split tunnel ([RulePresets]).
	Rules   []Rule
	Chains  []Chain
	Presets RulePresets
	// SpaceName is the space's name, of which [Zones] makes the DNS zones of its nodes. This
	// name and the nodes' are only for a node with LAN or tunnel on.
	SpaceName string
	// Outside is only for a node with a link of the transport "p2p".
	Outside Outside
	// TelemetryKey is the key of the admin's program that a node with ingress, relay or egress
	// on seals its reports to (package telemetry). Zero: it makes none.
	TelemetryKey NodePublicKey
}

// NodeSettings are what the node itself is.
type NodeSettings struct {
	ID NodeID
	Switches
	// IPv4 and IPv6 are the node's addresses in the space, and IPv4Network and IPv6Network the
	// space's networks around them ([IsOverlayIPv4], [IsOverlayIPv6]). All four are set.
	IPv4, IPv6               netip.Addr
	IPv4Network, IPv6Network netip.Prefix
	Listeners                []Listener
	// MaxOverlayMTU is the longest packet, in bytes, that the links past the node's neighbors
	// carry; 0 when there are none.
	MaxOverlayMTU uint32
	Name          string // empty, or as [CheckLabel] wants it
	Defaults      Defaults
}

// AcceptsInbound reports whether the node may take connections by in: its ingress is on, or
// the link needs none. [Build] lets no other link into a map, but a node that serves another
// admin's space should ask too.
func (n *NodeSettings) AcceptsInbound(in InboundLink) bool {
	return n.Ingress || in.WithoutIngress
}

// Listener is where a node takes connections.
type Listener struct {
	Transport string // as [CheckTransport] wants it
	// Address may have an unspecified IP address: then it is every address of its family. The
	// zero value is none, for a transport that needs none.
	Address netip.AddrPort
	// Settings are the transport's own, at most 4096 bytes. This package doesn't read them.
	Settings []byte
}

// Peer is a node that this one exchanges encrypted traffic with.
type Peer struct {
	ID           NodeID
	WireGuardKey WireGuardKey
	Addresses    []netip.Addr // in the space
	// Paths are the ways to it, the one to prefer first.
	Paths []Path
	// Fastest: this node prefers the path with the shortest round trip instead, and the peer,
	// which has Follow set for this node, answers by the same.
	Fastest bool
	Follow  bool
	// Sleeps: the peer may, as a phone does. Leave it alone while there is no traffic with it.
	Sleeps bool
	// ExitOnly: the peer goes out to the internet through this node, and the two don't talk
	// otherwise.
	ExitOnly bool
	// Hears: the two nodes' programs hear each other's broadcasts, what they send to everybody
	// on the network or to a group.
	Hears bool
	Name  string // empty, or as [CheckLabel] wants it
}

// Path is a way to a peer. It is named by the neighbor it begins with, which is the peer itself
// where the two have a link. The nodes further on know the rest ([Route]).
type Path struct {
	FirstHop NodeID
}

// Link is a neighbor that this node connects to.
type Link struct {
	Peer NodeID
	// Endpoints are the ways to connect, the one to prefer first, at least one. Those with
	// FallbackOnly come last.
	Endpoints []Endpoint
	// Suspend says whether the link is closed while it carries nothing. Nil leaves it to the
	// two nodes.
	Suspend *bool
}

// Endpoint is one way to connect to a neighbor.
type Endpoint struct {
	Transport string // as [CheckTransport] wants it
	// Address is an IP address and a port, never a name, so that a node asks no DNS server
	// before it is connected. The zero value is none, for a transport that needs none.
	Address netip.AddrPort
	// Credential is the secret that the node proves who it is with, 1 to 1024 bytes.
	Credential []byte
	// Settings are the transport's own, at most 4096 bytes. For the built-in transports
	// package linksettings has them.
	Settings []byte
	// Shaping is how the node pads and delays what it sends on the link: an encoded Shaping
	// message of this module's package proto/gen/thinkpol/transport/v1. Empty is not at all.
	Shaping []byte
	// LinkMTU is the MTU of the network under the link, with the IP header; 0 is the
	// transport's default.
	LinkMTU uint32
	// Previous is the credential before this one, or nil.
	Previous *PreviousCredential
	// FallbackOnly: it is tried only while the others fail, and the node's user can't pick it.
	FallbackOnly bool
	// ByEgressInterface: connect through the network interface that the node lets internet
	// traffic out by. Only for a node with LAN and tunnel off.
	ByEgressInterface bool
}

// PreviousCredential is what a link had before its secret last changed. Until its end it still
// connects two nodes of which only one has the new map.
type PreviousCredential struct {
	Credential []byte
	// Settings are those that went with it, in an [Endpoint] only.
	Settings []byte
	// Until is its end, to the second.
	Until time.Time
}

// InboundLink is a neighbor that may connect to this node's listeners.
type InboundLink struct {
	Peer NodeID
	// WithoutIngress: the node takes it with ingress off too. The function [WithoutIngress]
	// says when a map may have that.
	WithoutIngress bool
	Transport      string
	// Credential is what the transport checks the neighbor's credential by: a hash or a public
	// key where it can, the same secret with the built-in ones. No two links of a node with the
	// same transport have the same.
	Credential []byte
	Settings   []byte
	Shaping    []byte // for what this node sends, as in [Endpoint]
	LinkMTU    uint32
	// Previous is taken too until its end; nil is none.
	Previous *PreviousCredential
}

// Place lets one machine that isn't in the space yet connect to this node and ask to join, and
// nothing else (package join). An approved machine is in the section as a [Peer] with the same
// id. The place stays beside it, so that the machine can hear of it, until the machine has
// connected by its own credential, or until Until.
type Place struct {
	// Node is the id that the machine will have.
	Node      NodeID
	Transport string
	// Credential, Settings and Shaping are as in an [InboundLink]. With the transport "p2p" the
	// credential is a WireGuard private key made for the place.
	Credential []byte
	Settings   []byte
	Shaping    []byte
	// Until is its end, to the second.
	Until time.Time
	// Declined: the admin said no, and the place stays only to tell the machine.
	Declined bool
}

// Route is where a node with relay on passes on the traffic for one node.
type Route struct {
	Destination NodeID
	// NextHops are the neighbors to pass it to, the one to prefer first. It may be Destination
	// itself.
	NextHops []NodeID
	// Follow: answer by the way that the destination picks ([Peer].Fastest).
	Follow bool
}

const (
	maxTransportName = 32
	maxCredential    = 1024
	maxSettings      = 4096
	// MaxPlaces is the most places a node may have.
	MaxPlaces = 32
)

// The ranges that spaces take their networks from: the shared address space of RFC 6598, and the
// locally assigned half of RFC 4193's unique local addresses.
var (
	CGNAT = netip.MustParsePrefix("100.64.0.0/10")
	ULA   = netip.MustParsePrefix("fd00::/8")
)

// IsOverlayIPv4 reports whether p can be a space's IPv4 network: a prefix inside [CGNAT], without
// bits set past its length.
func IsOverlayIPv4(p netip.Prefix) bool {
	return p.IsValid() && p.Addr().Is4() && p == p.Masked() &&
		CGNAT.Contains(p.Addr()) && p.Bits() >= CGNAT.Bits()
}

// IsOverlayIPv6 reports whether p can be a space's IPv6 network: a /48 inside [ULA], without bits
// set past its length.
func IsOverlayIPv6(p netip.Prefix) bool {
	return p.IsValid() && p.Addr().Is6() && !p.Addr().Is4In6() && p == p.Masked() &&
		ULA.Contains(p.Addr()) && p.Bits() == 48
}

// wellFormed is what every reader checks: a section a node can use without
// tripping over itself or acting outside the space. Lengths and canonical
// encodings are checked when decoding. Policy is Build's (see validate).
func (s *Section) wellFormed() error {
	if s.Node.ID.IsZero() {
		return errors.New("node id is zero")
	}
	if err := s.Node.addressesWellFormed(); err != nil {
		return err
	}
	// Relaying is explicit: a node never forwards for others unless its
	// section says it may, whatever routes it carries.
	if len(s.Routes) > 0 && !s.Node.Relay {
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
	if err := s.placesWellFormed(); err != nil {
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

// addressesWellFormed is the readers' check too. Off the wire only "outside the
// overlay networks" can't happen: the network is the address masked.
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

func (s *Section) otherNode(what string, id NodeID) error {
	if id.IsZero() {
		return fmt.Errorf("%s: node id is zero", what)
	}
	if id == s.Node.ID {
		return fmt.Errorf("%s: names the node itself", what)
	}
	return nil
}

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

func (s *Section) placesWellFormed() error {
	places := make(map[NodeID]bool, len(s.Places))
	for _, p := range s.Places {
		if err := s.otherNode("place", p.Node); err != nil {
			return err
		}
		if places[p.Node] {
			return fmt.Errorf("place %v listed twice", p.Node)
		}
		places[p.Node] = true
	}
	return nil
}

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

// validate is Build's check: well-formed, plus policy. Readers don't repeat it,
// so it can tighten without breaking maps already out there.
func (s *Section) validate(headerBlobs []BlobRef) error {
	if err := s.wellFormed(); err != nil {
		return err
	}
	if err := s.validateNode(); err != nil {
		return err
	}
	if !s.TelemetryKey.IsZero() && !s.Node.ingressRelayOrEgress() {
		return errors.New("a telemetry key on a node without ingress, relay and egress")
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
	if err := errors.Join(s.validateNames(), s.Outside.Validate()); err != nil {
		return err
	}
	return s.validateRules()
}

type transportAddr struct {
	transport string
	address   netip.AddrPort
}

func (s *Section) validateNode() error {
	n := &s.Node
	listeners := make(map[transportAddr]bool, len(n.Listeners))
	for _, l := range n.Listeners {
		if err := CheckTransport(l.Transport); err != nil {
			return fmt.Errorf("listener: %w", err)
		}
		if err := checkAddrPort(l.Transport, l.Address); err != nil {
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
	return n.Defaults.validate()
}

type transportCredential struct{ transport, credential string }

// fallbacksLast: the first endpoint is none, and nothing else follows one.
func fallbacksLast(endpoints []Endpoint) bool {
	i := slices.IndexFunc(endpoints, func(e Endpoint) bool { return e.FallbackOnly })
	return i < 0 || i > 0 && !slices.ContainsFunc(endpoints[i:], func(e Endpoint) bool { return !e.FallbackOnly })
}

// validateLinks returns the nodes adjacent by a link either way.
func (s *Section) validateLinks() (map[NodeID]bool, error) {
	n := &s.Node
	adjacent := make(map[NodeID]bool, len(s.Links)+len(s.Inbound))
	for _, l := range s.Links {
		adjacent[l.Peer] = true
		if len(l.Endpoints) == 0 {
			return nil, fmt.Errorf("link to %v: no endpoints", l.Peer)
		}
		endpoints := make(map[transportAddr]bool, len(l.Endpoints))
		if !fallbacksLast(l.Endpoints) {
			return nil, fmt.Errorf("link to %v: a fallback comes before the other endpoints", l.Peer)
		}
		for _, e := range l.Endpoints {
			if err := CheckTransport(e.Transport); err != nil {
				return nil, fmt.Errorf("link to %v: %w", l.Peer, err)
			}
			if e.ByEgressInterface && n.LANOrTunnel() {
				return nil, fmt.Errorf("link to %v: only a node that runs closed off has an egress interface", l.Peer)
			}
			if err := checkAddrPort(e.Transport, e.Address); err != nil {
				return nil, fmt.Errorf("link to %v: %w", l.Peer, err)
			}
			if e.Address.Addr().IsUnspecified() {
				return nil, fmt.Errorf("link to %v: endpoint %v has no address to dial", l.Peer, e.Address)
			}
			if err := cmp.Or(checkCredential(e.Credential), checkSettings(e.Settings, e.Shaping), checkPrevious(e.Previous)); err != nil {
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
	credentials := make(map[transportCredential]bool, len(s.Inbound)+len(s.Places))
	for _, in := range s.Inbound {
		adjacent[in.Peer] = true
		if !n.AcceptsInbound(in) {
			return nil, fmt.Errorf("inbound link from %v: needs ingress, which is off", in.Peer)
		}
		if err := CheckTransport(in.Transport); err != nil {
			return nil, fmt.Errorf("inbound link from %v: %w", in.Peer, err)
		}
		if err := cmp.Or(checkCredential(in.Credential), checkSettings(in.Settings, in.Shaping), checkPrevious(in.Previous)); err != nil {
			return nil, fmt.Errorf("inbound link from %v: %w", in.Peer, err)
		}
		accepted := [][]byte{in.Credential}
		if in.Previous != nil {
			accepted = append(accepted, in.Previous.Credential)
		}
		for _, c := range accepted {
			k := transportCredential{in.Transport, string(c)}
			if credentials[k] {
				return nil, fmt.Errorf("inbound link from %v: a credential listed twice on %s", in.Peer, in.Transport)
			}
			credentials[k] = true
		}
	}
	return adjacent, s.validatePlaces(credentials)
}

// credentials are the inbound links'.
func (s *Section) validatePlaces(credentials map[transportCredential]bool) error {
	if len(s.Places) > 0 && !s.Node.Ingress {
		return errors.New("places need a node with ingress")
	}
	if len(s.Places) > MaxPlaces {
		return fmt.Errorf("%d places, at most %d", len(s.Places), MaxPlaces)
	}
	for _, p := range s.Places {
		if err := errors.Join(CheckTransport(p.Transport), checkCredential(p.Credential), checkSettings(p.Settings, p.Shaping)); err != nil {
			return fmt.Errorf("place %v: %w", p.Node, err)
		}
		if p.Until.Unix() <= 0 {
			return fmt.Errorf("place %v: no end", p.Node)
		}
		k := transportCredential{p.Transport, string(p.Credential)}
		if credentials[k] {
			return fmt.Errorf("place %v: a credential listed twice on %s", p.Node, p.Transport)
		}
		credentials[k] = true
	}
	return nil
}

func (s *Section) validatePeers(adjacent map[NodeID]bool) error {
	n := &s.Node
	inOverlay := func(a netip.Addr) bool { return n.IPv4Network.Contains(a) || n.IPv6Network.Contains(a) }
	addresses := map[netip.Addr]bool{n.IPv4: true, n.IPv6: true}
	for _, p := range s.Peers {
		if p.WireGuardKey.IsZero() {
			return fmt.Errorf("peer %v: WireGuard key is zero", p.ID)
		}
		if p.ExitOnly && !n.Egress {
			return fmt.Errorf("peer %v: comes for the exit of a node with egress off", p.ID)
		}
		if p.Hears && (!n.LAN || p.ExitOnly) {
			return fmt.Errorf("peer %v: hears the broadcasts of a node that it doesn't reach", p.ID)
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

// CheckTransport returns an error if name can't be a transport's: 1 to 32 lowercase letters, digits
// and dashes, beginning with a letter.
func CheckTransport(name string) error {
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

// checkAddrPort lets a transport this package doesn't know have no address: the
// transport checks its endpoints itself.
func checkAddrPort(transport string, a netip.AddrPort) error {
	if a == (netip.AddrPort{}) && !linksettings.NeedsAddress(transport) {
		return nil
	}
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

func checkPrevious(p *PreviousCredential) error {
	if p == nil {
		return nil
	}
	if p.Until.Unix() <= 0 {
		return errors.New("a previous credential without an end")
	}
	return errors.Join(checkCredential(p.Credential), checkSettings(p.Settings))
}

// checkSettings decodes shaping with the transport port's rules, so the builder
// never publishes shaping that every node would refuse.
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

			MaxOverlayMtu: s.Node.MaxOverlayMTU,
			Ingress:       presence[netmapv1.Ingress](s.Node.Ingress),
			Relay:         presence[netmapv1.Relay](s.Node.Relay),
			Egress:        presence[netmapv1.Egress](s.Node.Egress),
			Lan:           presence[netmapv1.LAN](s.Node.LAN),
			Tunnel:        presence[netmapv1.Tunnel](s.Node.Tunnel),
			Defaults:      defaultsToProto(s.Node.Defaults),
		},
		Blobs: blobsToProto(s.Blobs),
	}
	for _, l := range s.Node.Listeners {
		pb.Node.Listeners = append(pb.Node.Listeners, &netmapv1.Listener{Transport: l.Transport, Address: AddrPortString(l.Address), Settings: l.Settings})
	}
	if s.Node.Name != "" || s.SpaceName != "" {
		pb.Dns = &netmapv1.DNS{Hostname: s.Node.Name, SpaceName: s.SpaceName}
	}
	for _, p := range s.Peers {
		pp := &netmapv1.Peer{Id: idBytes(p.ID), WireguardPublicKey: p.WireGuardKey[:], Name: p.Name,
			Fastest: presence[netmapv1.Fastest](p.Fastest), Follow: presence[netmapv1.Follow](p.Follow), Sleeps: presence[netmapv1.Sleeps](p.Sleeps), ExitOnly: presence[netmapv1.ExitOnly](p.ExitOnly),
			Hears: presence[netmapv1.Hears](p.Hears)}
		for _, a := range p.Addresses {
			pp.Addresses = append(pp.Addresses, addrString(a))
		}
		for _, path := range p.Paths {
			pp.Paths = append(pp.Paths, &netmapv1.Path{FirstHop: idBytes(path.FirstHop)})
		}
		pb.Peers = append(pb.Peers, pp)
	}
	for _, l := range s.Links {
		pl := &netmapv1.Link{Peer: idBytes(l.Peer), Suspend: l.Suspend}
		for _, e := range l.Endpoints {
			pl.Endpoints = append(pl.Endpoints, &netmapv1.Endpoint{
				Transport: e.Transport, Address: AddrPortString(e.Address), Credential: e.Credential, Settings: e.Settings, Shaping: e.Shaping, LinkMtu: e.LinkMTU,
				Previous: previousToProto(e.Previous), FallbackOnly: e.FallbackOnly, ByEgressInterface: e.ByEgressInterface,
			})
		}
		pb.Links = append(pb.Links, pl)
	}
	for _, in := range s.Inbound {
		pb.InboundAllowlist = append(pb.InboundAllowlist, &netmapv1.InboundLink{
			Peer: idBytes(in.Peer), WithoutIngress: presence[netmapv1.WithoutIngress](in.WithoutIngress), Transport: in.Transport,
			Credential: in.Credential, Settings: in.Settings, Shaping: in.Shaping, LinkMtu: in.LinkMTU,
			Previous: previousToProto(in.Previous),
		})
	}
	for _, p := range s.Places {
		pb.Places = append(pb.Places, &netmapv1.Place{
			Node: idBytes(p.Node), Transport: p.Transport, Credential: p.Credential, Settings: p.Settings, Shaping: p.Shaping,
			Until: p.Until.Unix(), Declined: presence[netmapv1.Declined](p.Declined),
		})
	}
	for _, r := range s.Routes {
		pb.Routes = append(pb.Routes, &netmapv1.Route{Destination: idBytes(r.Destination), NextHops: idsBytes(r.NextHops), Follow: presence[netmapv1.Follow](r.Follow)})
	}
	if !s.TelemetryKey.IsZero() {
		pb.TelemetryPublicKey = s.TelemetryKey[:]
	}
	rulesToProto(s, pb)
	outsideToProto(s.Outside, pb)
	return pb
}

// presence: the map's on/off settings are message presence, not bools.
func presence[T any](on bool) *T {
	if !on {
		return nil
	}
	return new(T)
}

// sectionFromProto decodes strictly: exact lengths and canonical text forms, so
// a value has one encoding. Unknown fields are ignored: new fields are added
// without a reader bump. The caller checks
// wellFormed.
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
	if s.Places, err = placesFromProto(pb.GetPlaces()); err != nil {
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
	if s.Outside, err = outsideFromProto(pb); err != nil {
		return s, err
	}
	if k := pb.GetTelemetryPublicKey(); len(k) > 0 {
		if s.TelemetryKey, err = toArray[NodePublicKey]("telemetry key", k); err != nil {
			return s, err
		}
		if err := s.TelemetryKey.Check(); err != nil {
			return s, err
		}
	}
	return s, nil
}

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
	node.MaxOverlayMTU, node.Defaults = n.GetMaxOverlayMtu(), defaultsFromProto(n.GetDefaults())
	node.Switches = Switches{
		Ingress: n.GetIngress() != nil, Relay: n.GetRelay() != nil, Egress: n.GetEgress() != nil, LAN: n.GetLan() != nil, Tunnel: n.GetTunnel() != nil,
	}
	for _, l := range n.GetListeners() {
		addr, err := parseAddrPort(l.GetAddress())
		if err != nil {
			return node, fmt.Errorf("listener: %w", err)
		}
		node.Listeners = append(node.Listeners, Listener{Transport: l.GetTransport(), Address: addr, Settings: l.GetSettings()})
	}
	return node, nil
}

func peersFromProto(pbs []*netmapv1.Peer) ([]Peer, error) {
	var peers []Peer
	var err error
	for _, pp := range pbs {
		p := Peer{Name: pp.GetName(), Fastest: pp.GetFastest() != nil, Follow: pp.GetFollow() != nil, Sleeps: pp.GetSleeps() != nil, ExitOnly: pp.GetExitOnly() != nil,
			Hears: pp.GetHears() != nil}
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

func linksFromProto(pbs []*netmapv1.Link) ([]Link, error) {
	var links []Link
	var err error
	for _, pl := range pbs {
		l := Link{Suspend: pl.Suspend}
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
				LinkMTU: e.GetLinkMtu(), Previous: previousFromProto(e.GetPrevious()),
				FallbackOnly: e.GetFallbackOnly(), ByEgressInterface: e.GetByEgressInterface(),
			})
		}
		links = append(links, l)
	}
	return links, nil
}

func inboundFromProto(pbs []*netmapv1.InboundLink) ([]InboundLink, error) {
	var inbound []InboundLink
	var err error
	for _, pin := range pbs {
		in := InboundLink{Transport: pin.GetTransport(), Credential: pin.GetCredential(), Settings: pin.GetSettings(), Shaping: pin.GetShaping(), LinkMTU: pin.GetLinkMtu(),
			Previous: previousFromProto(pin.GetPrevious()), WithoutIngress: pin.GetWithoutIngress() != nil}
		if in.Peer, err = toArray[NodeID]("inbound peer", pin.GetPeer()); err != nil {
			return nil, err
		}
		inbound = append(inbound, in)
	}
	return inbound, nil
}

func placesFromProto(pbs []*netmapv1.Place) ([]Place, error) {
	var places []Place
	for _, pp := range pbs {
		id, err := toArray[NodeID]("place", pp.GetNode())
		if err != nil {
			return nil, err
		}
		places = append(places, Place{
			Node: id, Transport: pp.GetTransport(), Credential: pp.GetCredential(), Settings: pp.GetSettings(), Shaping: pp.GetShaping(),
			Until: time.Unix(pp.GetUntil(), 0), Declined: pp.GetDeclined() != nil,
		})
	}
	return places, nil
}

func previousToProto(p *PreviousCredential) *netmapv1.PreviousCredential {
	if p == nil {
		return nil
	}
	return &netmapv1.PreviousCredential{Credential: p.Credential, Settings: p.Settings, Until: p.Until.Unix()}
}

func previousFromProto(pb *netmapv1.PreviousCredential) *PreviousCredential {
	if pb == nil {
		return nil
	}
	return &PreviousCredential{Credential: pb.GetCredential(), Settings: pb.GetSettings(), Until: time.Unix(pb.GetUntil(), 0)}
}

func routesFromProto(pbs []*netmapv1.Route) ([]Route, error) {
	var routes []Route
	var err error
	for _, pr := range pbs {
		r := Route{Follow: pr.GetFollow() != nil}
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

// AddrPortString returns a as text, and an empty string for the zero value.
func AddrPortString(a netip.AddrPort) string {
	if !a.IsValid() {
		return ""
	}
	return a.String()
}

// parseAddrPort accepts no host name, so none can reach a node through its map.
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
