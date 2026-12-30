package netmap

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"

	netmapv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/netmap/v1"
)

// Outside is the public servers that help two nodes find each other when they reach no node
// that could. Zero is none: then nobody outside the space hears of them.
type Outside struct {
	// STUN servers (RFC 8489) tell a node the address that others see it at.
	STUN []netip.AddrPort
	// NostrRelays, servers of the Nostr protocol, pass on sealed notes between nodes. Give
	// them to every section in the same order.
	NostrRelays []NostrRelay
}

// NostrRelay is one server of [Outside].
type NostrRelay struct {
	URL string // wss://host[:port][/path]
	// Address is the host's IPv4 address and port, as nodes ask no DNS for it.
	Address netip.AddrPort
}

// maxOutside is of each.
const maxOutside = 16

// Validate returns an error for more than 16 servers of a kind, one listed twice, an address
// that isn't IPv4 with a port, or a URL that [CheckNostrURL] refuses.
func (o Outside) Validate() error {
	if len(o.STUN) > maxOutside || len(o.NostrRelays) > maxOutside {
		return fmt.Errorf("%d STUN servers and %d Nostr relays, at most %d of each", len(o.STUN), len(o.NostrRelays), maxOutside)
	}
	seen := map[any]bool{}
	for _, a := range o.STUN {
		if err := checkOutside(a); err != nil {
			return fmt.Errorf("STUN server: %w", err)
		}
		if seen[a] {
			return fmt.Errorf("STUN server %v listed twice", a)
		}
		seen[a] = true
	}
	for _, r := range o.NostrRelays {
		if err := errors.Join(CheckNostrURL(r.URL), checkOutside(r.Address)); err != nil {
			return fmt.Errorf("nostr relay: %w", err)
		}
		if seen[r.URL] {
			return fmt.Errorf("nostr relay %s listed twice", r.URL)
		}
		seen[r.URL] = true
	}
	return nil
}

func checkOutside(a netip.AddrPort) error {
	if !a.Addr().Is4() || a.Addr().IsUnspecified() || a.Port() == 0 {
		return fmt.Errorf("address %v is not an IPv4 address and a port", a)
	}
	return nil
}

// CheckNostrURL returns an error if s isn't a relay's address: a wss URL of at most 256 bytes with
// a host, and without a user or a fragment.
func CheckNostrURL(s string) error {
	u, err := url.Parse(s)
	if err != nil {
		return err
	}
	if u.Scheme != "wss" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || len(s) > 256 {
		return fmt.Errorf("%q is not a Nostr relay's address, like wss://relay.example.net", s)
	}
	return nil
}

func outsideToProto(o Outside, pb *netmapv1.Section) {
	for _, a := range o.STUN {
		pb.StunServers = append(pb.StunServers, AddrPortString(a))
	}
	for _, r := range o.NostrRelays {
		pb.NostrRelays = append(pb.NostrRelays, &netmapv1.NostrRelay{Url: r.URL, Address: AddrPortString(r.Address)})
	}
}

func outsideFromProto(pb *netmapv1.Section) (o Outside, err error) {
	for _, s := range pb.GetStunServers() {
		a, err := parseAddrPort(s)
		if err != nil {
			return o, fmt.Errorf("STUN server: %w", err)
		}
		o.STUN = append(o.STUN, a)
	}
	for _, r := range pb.GetNostrRelays() {
		a, err := parseAddrPort(r.GetAddress())
		if err != nil {
			return o, fmt.Errorf("nostr relay: %w", err)
		}
		o.NostrRelays = append(o.NostrRelays, NostrRelay{URL: r.GetUrl(), Address: a})
	}
	return o, nil
}
