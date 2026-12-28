package netmap

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"

	netmapv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/netmap/v1"
)

// Outside is who outside the space helps its nodes find each other when they reach
// none of its servers. Zero: nobody hears of them.
type Outside struct {
	// STUN servers tell a node its outside address.
	STUN []netip.AddrPort
	// NostrRelays pass on the nodes' sealed notes. All sections have them in one order.
	NostrRelays []NostrRelay
}

type NostrRelay struct {
	URL string // wss://host[:port][/path]
	// Address is the host's: nodes ask no DNS.
	Address netip.AddrPort
}

// maxOutside is of each.
const maxOutside = 16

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
