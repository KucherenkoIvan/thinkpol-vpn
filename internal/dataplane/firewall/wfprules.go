//go:build darwin || windows || (linux && !android)

package firewall

import (
	"net/netip"
	"slices"
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

// The deciding half of Windows' guard and kill switch, built on every desktop OS so
// that its tests run on each. wfp_windows.go is the other half.

const (
	// wfpSlots is how many filters each of the two has names for.
	wfpSlots = 128
	// wfpAddresses is the most a filter gets: as many as Windows was seen to take
	// (cmd/thinkpol-probe). A country's list may have more.
	wfpAddresses = 10_000
)

// wfpRule is a filter, at one layer or more. Every condition set must hold, and any
// one value of it will do; nothing set is every flow.
type wfpRule struct {
	name   string
	block  bool
	layers []wfpLayer

	loopback bool
	agent    bool // the running program's file
	// system is Windows itself, and any packet that a program took out of the system
	// and sent again: Windows no longer knows whose it was.
	system bool
	// dnsClient is Windows' own DNS client (the service Dnscache), whatever port
	// it asks on.
	dnsClient bool
	tun       bool     // the flow is a TUN's; a forwarded packet leaves by it
	icmp6     []uint16 // message types
	proto     uint8
	localPort uint16
	ports     []uint16 // the other end's
	to        []netip.Prefix

	// Of forwarded packets only.
	fromTUN bool
	from    []netip.Prefix
}

// wfpLayer is where Windows asks about a flow: as this machine starts it, or as it
// takes one from outside. What belongs to a flow let through isn't asked about
// again until the filters change. Forwarded packets are asked about one by one.
type wfpLayer uint8

const (
	connect4 wfpLayer = iota
	connect6
	accept4
	accept6
	forward4
	forward6
)

var (
	everyLayer    = []wfpLayer{connect4, connect6, accept4, accept6}
	ipv4Layers    = []wfpLayer{connect4, accept4}
	ipv6Layers    = []wfpLayer{connect6, accept6}
	forwardLayers = []wfpLayer{forward4, forward6}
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

var (
	neighbourDiscovery = []uint16{133, 134, 135, 136, 137}
	multicastListeners = []uint16{130, 131, 132, 143} // MLD
)

// wfpShared starts both sets: what neither may stop, then DNS, which passes nowhere
// but there, whatever a set lets through below.
var wfpShared = []wfpRule{
	{name: "loopback", layers: everyLayer, loopback: true},
	{name: "thinkpol itself", layers: everyLayer, agent: true},
	{name: "into the tunnel", layers: everyLayer, tun: true},
	// Encrypted DNS too, on any port. Asking the local network's machines for
	// their own names (LLMNR, mDNS) is left to the rules below.
	{name: "Windows' DNS client past the tunnel, IPv4", block: true, layers: []wfpLayer{connect4}, dnsClient: true, to: notMulticast4},
	{name: "Windows' DNS client past the tunnel, IPv6", block: true, layers: []wfpLayer{connect6}, dnsClient: true, to: notMulticast6},
	{name: "DNS past the tunnel", block: true, layers: everyLayer, ports: []uint16{53, 853}},
}

// guardFilters are the guard's, the first that matches deciding. IPv4 past the
// tunnel, DNS and the space aside, is the kill switch's.
func guardFilters(e routetable.Exempt) []wfpRule {
	overlay4, overlay6 := byFamily(e.Overlay)
	return finish(e.TUN, slices.Concat(wfpShared, []wfpRule{
		{name: "the space past the tunnel, IPv4", block: true, layers: []wfpLayer{connect4}, to: overlay4},
		{name: "the space past the tunnel, IPv6", block: true, layers: []wfpLayer{connect6}, to: overlay6},
		{name: "IPv6 neighbours", layers: ipv6Layers, icmp6: neighbourDiscovery},
		{name: directIPv6, layers: ipv6Layers, to: e.Prefixes6()},
		{name: "IPv6 past the tunnel", block: true, layers: ipv6Layers},
	}))
}

// sentAgain passes thinkpol's own packets that another program took and sent again, by
// where they go: a program's own to there is refused when the program sends it, before
// anyone can take it. A filter for each local port, as there are names for few.
func sentAgain(ways []LearnedWay) (out []wfpRule) {
	for _, w := range ways {
		r := wfpRule{name: "thinkpol's, sent again", layers: []wfpLayer{connect4}, system: true, proto: syscall.IPPROTO_UDP, localPort: w.From}
		if w.TCP {
			r.proto = syscall.IPPROTO_TCP
		}
		i := slices.IndexFunc(out, func(o wfpRule) bool { return o.proto == r.proto && o.localPort == r.localPort })
		if i < 0 {
			i, out = len(out), append(out, r)
		}
		if to := netip.PrefixFrom(w.To.Addr(), 32); !slices.Contains(out[i].to, to) {
			out[i].to = append(out[i].to, to)
		}
		if !slices.Contains(out[i].ports, w.To.Port()) {
			out[i].ports = append(out[i].ports, w.To.Port())
		}
	}
	return out
}

// killSwitchFilters are the kill switch's, the first that matches deciding. Mark,
// Upstreams and NoDNS have no filter: thinkpol passes as a program, and other
// programs' DNS not at all.
func killSwitchFilters(r KillSwitchRules) []wfpRule {
	var b lists.Builder
	b.AddSet(r.Allow)
	b.AddSet(r.Direct)
	allowed, _ := b.Build()
	allowed4, allowed6 := byFamily(allowed.Prefixes())
	// Not the local network: a forwarded packet's port can't be told, so it may be a lookup.
	forwarded4, forwarded6 := byFamily(allowed.Minus(lists.Local()).Prefixes())
	return finish(r.TUN, slices.Concat(wfpShared, sentAgain(r.Learned), []wfpRule{
		{name: "allowed, IPv4", layers: ipv4Layers, to: allowed4},
		{name: "allowed, IPv6", layers: ipv6Layers, to: allowed6},
		{name: "DHCP", layers: ipv4Layers, proto: syscall.IPPROTO_UDP, localPort: 68, ports: []uint16{67}},
		{name: "DHCPv6", layers: ipv6Layers, proto: syscall.IPPROTO_UDP, localPort: 546, ports: []uint16{547}, to: mustPrefixes("ff02::1:2/128", "fe80::/10")},
		{name: "IPv6 neighbours", layers: ipv6Layers, icmp6: neighbourDiscovery},
		{name: "IPv6 multicast listeners", layers: ipv6Layers, icmp6: multicastListeners, to: mustPrefixes("ff00::/8", "fe80::/10")},
		{name: "forwarded into the tunnel", layers: forwardLayers, tun: true},
		{name: "forwarded out of the tunnel", layers: forwardLayers, fromTUN: true},
		{name: "forwarded, allowed, IPv4", layers: []wfpLayer{forward4}, to: forwarded4},
		{name: "forwarded, allowed, IPv6", layers: []wfpLayer{forward6}, to: forwarded6},
		{name: "forwarded, answers, IPv4", layers: []wfpLayer{forward4}, from: forwarded4},
		{name: "forwarded, answers, IPv6", layers: []wfpLayer{forward6}, from: forwarded6},
		{name: "everything else", block: true, layers: slices.Concat(everyLayer, forwardLayers)},
	}))
}

// byFamily gives a family without any an empty slice, not nil (finish).
func byFamily(ps []netip.Prefix) (v4, v6 []netip.Prefix) {
	v4, v6 = []netip.Prefix{}, []netip.Prefix{}
	for _, p := range ps {
		if p.Addr().Is4() {
			v4 = append(v4, p)
		} else {
			v6 = append(v6, p)
		}
	}
	return v4, v6
}

// finish takes out the rules for no address, which without the condition would take
// everything, and the TUN's while there is none, and splits those for too many.
func finish(tun string, rules []wfpRule) []wfpRule {
	var out []wfpRule
	for _, r := range rules {
		switch {
		case tun == "" && (r.tun || r.fromTUN):
		case r.to != nil:
			for part := range slices.Chunk(r.to, wfpAddresses) {
				r.to = part
				out = append(out, r)
			}
		case r.from != nil:
			for part := range slices.Chunk(r.from, wfpAddresses) {
				r.from = part
				out = append(out, r)
			}
		default:
			out = append(out, r)
		}
	}
	return out
}
