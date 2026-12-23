//go:build darwin || windows || (linux && !android)

package firewall

import (
	"net/netip"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// The Windows guard's deciding half, built on every desktop OS so that its tests
// run on each. guard_windows.go is the other half.

// wfpRule is a filter of the guard, at one layer or more. Every condition set must
// hold, and any one value of it will do; nothing set is every flow.
type wfpRule struct {
	name   string
	block  bool
	layers []wfpLayer

	loopback bool
	agent    bool // the running program's file
	// dnsClient is Windows' own DNS client (the service Dnscache), whatever port
	// it asks on.
	dnsClient bool
	tun       bool
	// neighbours: ICMPv6 neighbour and router discovery.
	neighbours bool
	ports      []uint16 // the other end's
	to         []netip.Prefix
}

// wfpLayer is where Windows asks about a flow: as this machine starts it, or as it
// takes one from outside. What belongs to a flow let through isn't asked about
// again until the filters change.
type wfpLayer uint8

const (
	connect4 wfpLayer = iota
	connect6
	accept4
	accept6
)

var (
	everyLayer = []wfpLayer{connect4, connect6, accept4, accept6}
	ipv6Layers = []wfpLayer{connect6, accept6}
)

// directIPv6 names the filter whose addresses diag shows.
const directIPv6 = "direct IPv6"

// notMulticast4 and notMulticast6 are every address but the multicast ones.
var (
	notMulticast4 = mustPrefixes("0.0.0.0/1", "128.0.0.0/2", "192.0.0.0/3", "240.0.0.0/4")
	notMulticast6 = mustPrefixes("::/1", "8000::/2", "c000::/3", "e000::/4", "f000::/5", "f800::/6", "fc00::/7", "fe00::/8")
)

func mustPrefixes(ps ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ps))
	for i, p := range ps {
		out[i] = netip.MustParsePrefix(p)
	}
	return out
}

// wfpRules are the guard's filters, the first that matches deciding. IPv4 past
// the tunnel, DNS and the space aside, is the kill switch's.
func wfpRules(e routetable.Exempt) []wfpRule {
	overlay4, overlay6 := []netip.Prefix{}, []netip.Prefix{}
	for _, p := range e.Overlay {
		if p.Addr().Is4() {
			overlay4 = append(overlay4, p)
		} else {
			overlay6 = append(overlay6, p)
		}
	}
	rules := []wfpRule{
		{name: "loopback", layers: everyLayer, loopback: true},
		{name: "thinkpol itself", layers: everyLayer, agent: true},
		{name: "into the tunnel", layers: everyLayer, tun: true},
		// Encrypted DNS too, on any port. Asking the local network's machines for
		// their own names (LLMNR, mDNS) goes on.
		{name: "Windows' DNS client past the tunnel, IPv4", block: true, layers: []wfpLayer{connect4}, dnsClient: true, to: notMulticast4},
		{name: "Windows' DNS client past the tunnel, IPv6", block: true, layers: []wfpLayer{connect6}, dnsClient: true, to: notMulticast6},
		{name: "DNS past the tunnel", block: true, layers: everyLayer, ports: []uint16{53, 853}},
		{name: "the space past the tunnel, IPv4", block: true, layers: []wfpLayer{connect4}, to: overlay4},
		{name: "the space past the tunnel, IPv6", block: true, layers: []wfpLayer{connect6}, to: overlay6},
		{name: "IPv6 neighbours", layers: ipv6Layers, neighbours: true},
		{name: directIPv6, layers: ipv6Layers, to: e.Prefixes6()},
		{name: "IPv6 past the tunnel", block: true, layers: ipv6Layers},
	}
	// None is no rule: without the condition it would take everything.
	return slices.DeleteFunc(rules, func(r wfpRule) bool { return r.to != nil && len(r.to) == 0 })
}
