//go:build darwin || windows || (linux && !android)

package firewall

import (
	"errors"
	"net/netip"
	"slices"
	"syscall"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

// wfpFlow is what Windows knows of a flow, or of a forwarded packet, when it asks.
type wfpFlow struct {
	who       string // "agent", "dnscache", "system" or any other program
	tun       bool   // it leaves or arrives by the TUN, not the network card
	to        string // the other end; loopback is told by it
	port      uint16
	localPort uint16
	tcp       bool   // else UDP, where the ports matter
	icmp6     uint16 // the message's type
	inbound   bool

	from    string // a forwarded packet's source: only these have one
	fromTUN bool
}

func (f wfpFlow) passes(rules []wfpRule) bool {
	to := netip.MustParseAddr(f.to)
	layer, from := connect4, netip.Addr{}
	switch {
	case f.from != "":
		layer, from = forward4, netip.MustParseAddr(f.from)
	case f.inbound:
		layer = accept4
	}
	if to.Is6() {
		layer++
	}
	in := func(ps []netip.Prefix, a netip.Addr) bool {
		return len(ps) == 0 || slices.ContainsFunc(ps, func(p netip.Prefix) bool { return p.Contains(a) })
	}
	for _, r := range rules {
		if slices.Contains(r.layers, layer) &&
			(!r.loopback || to.IsLoopback()) && (!r.agent || f.who == "agent") && (!r.system || f.who == "system") && (!r.dnsClient || f.who == "dnscache") &&
			(!r.tun || f.tun) && (!r.fromTUN || f.fromTUN) && (r.icmp6 == nil || slices.Contains(r.icmp6, f.icmp6)) &&
			(r.proto == 0 || (r.proto == syscall.IPPROTO_TCP) == f.tcp) && (r.localPort == 0 || r.localPort == f.localPort) && (r.ports == nil || slices.Contains(r.ports, f.port)) &&
			in(r.to, to) && in(r.from, from) {
			return !r.block
		}
	}
	return true
}

type wfpCase struct {
	what   string
	f      wfpFlow
	passes bool
}

func checkFlows(t *testing.T, set string, rules []wfpRule, cases []wfpCase) {
	t.Helper()
	for _, tc := range cases {
		if got := tc.f.passes(rules); got != tc.passes {
			t.Errorf("%s: %s: passes %v, want %v", set, tc.what, got, tc.passes)
		}
	}
}

func addresses(t *testing.T, ps ...string) *lists.Set {
	t.Helper()
	var b lists.Builder
	for _, p := range ps {
		if err := b.AddPrefix(netip.MustParsePrefix(p)); err != nil {
			t.Fatal(err)
		}
	}
	s, _ := b.Build()
	return s
}

func TestWindowsGuardLetsOutOnlyWhatMayGoAroundTheTunnel(t *testing.T) {
	direct := addresses(t, "192.0.2.0/24", "2001:db8:d::/48", "fc00::/7")
	rules := guardFilters(routetable.Exempt{TUN: "thinkpol", Direct: direct,
		Overlay:   []netip.Prefix{netip.MustParsePrefix("100.64.0.0/24"), netip.MustParsePrefix("fd12:3456:789a::/48"), netip.MustParsePrefix("198.18.0.0/15")},
		Upstreams: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53")}})
	checkFlows(t, "the guard", rules, []wfpCase{
		{"a program's lookup through the tunnel", wfpFlow{who: "app", tun: true, to: "100.64.0.1", port: 53}, true},
		{"the DNS client's through the tunnel", wfpFlow{who: "dnscache", tun: true, to: "fd12:3456:789a::1", port: 53}, true},
		{"a program asking the router", wfpFlow{who: "app", to: "192.0.2.53", port: 53}, false},
		{"over TLS", wfpFlow{who: "app", to: "192.0.2.53", port: 853}, false},
		{"over IPv6, though direct", wfpFlow{who: "app", to: "2001:db8:d::53", port: 53}, false},
		{"a resolver's packet first", wfpFlow{who: "app", to: "192.0.2.53", port: 53, inbound: true}, false},
		{"the DNS client asking the router", wfpFlow{who: "dnscache", to: "192.0.2.53", port: 53}, false},
		{"the DNS client over HTTPS", wfpFlow{who: "dnscache", to: "192.0.2.53", port: 443}, false},
		{"the DNS client over HTTPS and IPv6", wfpFlow{who: "dnscache", to: "2001:db8:d::53", port: 443}, false},
		{"the DNS client over link-local IPv6", wfpFlow{who: "dnscache", to: "fe80::1", port: 53}, false},
		{"mDNS", wfpFlow{who: "dnscache", to: "224.0.0.251", port: 5353}, true},
		{"mDNS over IPv6", wfpFlow{who: "dnscache", to: "ff02::fb", port: 5353}, true},
		{"the node's resolver asking its upstream", wfpFlow{who: "agent", to: "192.0.2.53", port: 53}, true},
		{"a link over IPv6", wfpFlow{who: "agent", to: "2001:db8::7", port: 443}, true},
		{"a resolver on this machine", wfpFlow{who: "app", to: "127.0.0.54", port: 53}, true},

		{"IPv6 through the tunnel", wfpFlow{who: "app", tun: true, to: "2001:db8::80", port: 443}, true},
		{"IPv6 past it", wfpFlow{who: "app", to: "2001:db8::80", port: 443}, false},
		{"someone's IPv6 connection to this machine", wfpFlow{who: "app", to: "2001:db8::80", port: 40000, inbound: true}, false},
		{"IPv6 the rules send direct", wfpFlow{who: "app", to: "2001:db8:d::80", port: 443}, true},
		{"IPv6 on the link", wfpFlow{who: "app", to: "fe80::1", port: 443}, true},
		{"a neighbour's question", wfpFlow{who: "system", to: "2001:db8::1", icmp6: 135, inbound: true}, true},
		{"IPv4", wfpFlow{who: "app", to: "203.0.113.80", port: 443}, true},

		{"a peer past the tunnel", wfpFlow{who: "app", to: "100.64.0.9", port: 22}, false},
		{"a peer past the tunnel over IPv6, though direct", wfpFlow{who: "app", to: "fd12:3456:789a::9", port: 22}, false},
		{"a direct site by its own TUN", wfpFlow{who: "app", tun: true, to: "198.19.0.9", port: 443}, true},
		{"a site's address past both TUNs", wfpFlow{who: "app", to: "198.19.0.9", port: 443}, false},
		{"a lease from a server in the space's range", wfpFlow{who: "app", to: "100.64.0.1", port: 67, inbound: true}, true},
	})
	// The TUN not found: nothing passes for it, whatever adapter it is.
	if f := (wfpFlow{who: "app", tun: true, to: "2001:db8::80", port: 443}); f.passes(guardFilters(routetable.Exempt{})) {
		t.Error("without a TUN IPv6 passes")
	}
	// Before the first map there may be no overlay: no rule for it, rather than
	// one that takes everything.
	if f := (wfpFlow{who: "app", to: "203.0.113.80", port: 443}); !f.passes(guardFilters(routetable.Exempt{TUN: "thinkpol"})) {
		t.Error("without an overlay IPv4 is refused")
	}
}

func TestWindowsKillSwitchLetsOutOnlyItsRules(t *testing.T) {
	const entry, entry6, direct, elsewhere, router = "198.51.100.7", "2001:db8:e::7", "192.0.2.80", "203.0.113.80", "192.168.1.1"
	entries := []string{entry + "/32", entry6 + "/128"}
	down := KillSwitchRules{Allow: addresses(t, entries...)}
	lan := KillSwitchRules{Allow: addresses(t, append([]string{"192.168.1.0/24", "fe80::/10", "224.0.0.0/24", "ff02::/16"}, entries...)...)}
	up := KillSwitchRules{TUN: "thinkpol", Allow: down.Allow, Direct: addresses(t, "192.0.2.0/24", "2001:db8:d::/48", "10.0.0.0/8")}

	always := []wfpCase{
		{"thinkpol asking a resolver", wfpFlow{who: "agent", to: elsewhere, port: 53}, true},
		{"a page on this machine", wfpFlow{who: "app", to: "127.0.0.1", port: 8080}, true},
		{"the same over IPv6, from the other side", wfpFlow{who: "app", to: "::1", port: 8080, inbound: true}, true},
		{"any program to an entry", wfpFlow{who: "app", to: entry, port: 443}, true},
		{"any program to an entry over IPv6", wfpFlow{who: "app", to: entry6, port: 443}, true},
		{"a page", wfpFlow{who: "app", to: elsewhere, port: 443}, false},
		{"a page over IPv6", wfpFlow{who: "app", to: "2001:db8::80", port: 443}, false},
		{"a ping", wfpFlow{who: "system", to: elsewhere}, false},
		{"someone's connection to this machine", wfpFlow{who: "app", to: elsewhere, port: 40000, inbound: true}, false},
		{"the same over IPv6", wfpFlow{who: "app", to: "2001:db8::80", port: 40000, inbound: true}, false},
		{"a lookup at the router", wfpFlow{who: "app", to: router, port: 53}, false},
		{"a lookup at an entry", wfpFlow{who: "app", to: entry, port: 53}, false},
		{"the DNS client at an entry over HTTPS", wfpFlow{who: "dnscache", to: entry, port: 443}, false},

		{"asking for a lease", wfpFlow{who: "dhcp", to: "255.255.255.255", port: 67, localPort: 68}, true},
		{"renewing it", wfpFlow{who: "dhcp", to: router, port: 67, localPort: 68}, true},
		{"the lease", wfpFlow{who: "dhcp", to: router, port: 67, localPort: 68, inbound: true}, true},
		{"asking for an IPv6 lease", wfpFlow{who: "dhcp", to: "ff02::1:2", port: 547, localPort: 546}, true},
		{"the IPv6 lease", wfpFlow{who: "dhcp", to: "fe80::1", port: 547, localPort: 546, inbound: true}, true},
		{"an IPv6 lease from afar", wfpFlow{who: "dhcp", to: "2001:db8::80", port: 547, localPort: 546}, false},
		{"another program on DHCP's far port", wfpFlow{who: "app", to: elsewhere, port: 67, localPort: 40000}, false},
		{"another program on DHCP's near port", wfpFlow{who: "app", to: elsewhere, port: 4000, localPort: 68}, false},
		{"a neighbour asked for", wfpFlow{who: "system", to: "ff02::1:ff00:1", icmp6: 135}, true},
		{"a router's advertisement", wfpFlow{who: "system", to: "fe80::1", icmp6: 134, inbound: true}, true},
		{"a group joined", wfpFlow{who: "system", to: "ff02::16", icmp6: 143}, true},
		{"a router asking for groups", wfpFlow{who: "system", to: "fe80::1", icmp6: 130, inbound: true}, true},
		{"a group's message to elsewhere", wfpFlow{who: "system", to: "2001:db8::80", icmp6: 143}, false},
		{"an IPv6 ping", wfpFlow{who: "system", to: "2001:db8::80", icmp6: 128}, false},

		{"a forwarded packet", wfpFlow{from: "172.20.0.2", to: elsewhere}, false},
		{"a forwarded packet over IPv6", wfpFlow{from: "fd00::2", to: "2001:db8::80"}, false},
		{"a forwarded packet to an entry", wfpFlow{from: "172.20.0.2", to: entry}, true},
		{"an entry's answer to it", wfpFlow{from: entry, to: "172.20.0.2"}, true},
		{"a forwarded packet to an entry over IPv6", wfpFlow{from: "fd00::2", to: entry6}, true},
		{"an entry's answer to it over IPv6", wfpFlow{from: entry6, to: "fd00::2"}, true},
		{"a forwarded packet to the local network, maybe a lookup", wfpFlow{from: "172.20.0.2", to: router}, false},
	}
	lanRefused := []wfpCase{
		{"another program on DHCPv6's far port", wfpFlow{who: "app", to: "fe80::1", port: 547, localPort: 40000}, false},
		{"a printer", wfpFlow{who: "app", to: "192.168.1.9", port: 631}, false},
		{"a printer over IPv6", wfpFlow{who: "app", to: "fe80::9", port: 631}, false},
		{"mDNS", wfpFlow{who: "dnscache", to: "224.0.0.251", port: 5353}, false},
	}
	// A crash leaves the address of a TUN that is gone: nothing goes by it.
	nothingDirect := []wfpCase{
		{"what the rules send direct", wfpFlow{who: "app", to: direct, port: 443}, false},
		{"the same forwarded", wfpFlow{from: "172.20.0.2", to: direct}, false},
		{"by an adapter that has the tunnel's place", wfpFlow{who: "app", tun: true, to: elsewhere, port: 443}, false},
		{"forwarded into it", wfpFlow{tun: true, from: "172.20.0.2", to: elsewhere}, false},
	}
	for set, tc := range map[string]struct {
		r     KillSwitchRules
		cases []wfpCase
	}{
		"down": {down, slices.Concat(lanRefused, nothingDirect)},
		"down, local network allowed": {lan, append([]wfpCase{
			{"a printer", wfpFlow{who: "app", to: "192.168.1.9", port: 631}, true},
			{"a neighbour's ssh to this machine", wfpFlow{who: "app", to: "192.168.1.9", port: 40000, inbound: true}, true},
			{"mDNS", wfpFlow{who: "dnscache", to: "224.0.0.251", port: 5353}, true},
			{"the DNS client at the router over HTTPS", wfpFlow{who: "dnscache", to: router, port: 443}, false},
			{"a lookup at the router over IPv6", wfpFlow{who: "app", to: "fe80::1", port: 53}, false},
		}, nothingDirect...)},
		"up": {up, append([]wfpCase{
			{"a page through the tunnel", wfpFlow{who: "app", tun: true, to: elsewhere, port: 443}, true},
			{"a lookup through the tunnel", wfpFlow{who: "dnscache", tun: true, to: "100.64.0.1", port: 53}, true},
			{"a peer's connection to this machine", wfpFlow{who: "app", tun: true, to: "100.64.0.9", port: 40000, inbound: true}, true},
			{"what the rules send direct", wfpFlow{who: "app", to: direct, port: 443}, true},
			{"the same over IPv6", wfpFlow{who: "app", to: "2001:db8:d::80", port: 443}, true},
			{"a lookup at a direct address", wfpFlow{who: "app", to: direct, port: 53}, false},
			{"forwarded into the tunnel", wfpFlow{tun: true, from: "172.20.0.2", to: elsewhere}, true},
			{"forwarded out of it", wfpFlow{fromTUN: true, from: elsewhere, to: "172.20.0.2"}, true},
			{"forwarded, direct", wfpFlow{from: "172.20.0.2", to: direct}, true},
			{"forwarded, a direct answer", wfpFlow{from: direct, to: "172.20.0.2"}, true},
			{"forwarded to a private address sent direct", wfpFlow{from: "172.20.0.2", to: "10.0.0.53"}, false},
		}, lanRefused...)},
	} {
		checkFlows(t, set, killSwitchFilters(tc.r), slices.Concat(always, tc.cases))
	}

	// Without an address to let through there is no filter for it, rather than one
	// that takes everything.
	none := killSwitchFilters(KillSwitchRules{Allow: addresses(t)})
	for _, f := range []wfpFlow{{who: "app", to: elsewhere, port: 443}, {who: "app", to: "2001:db8::80", port: 443}, {from: "172.20.0.2", to: elsewhere}} {
		if f.passes(none) {
			t.Errorf("without an entry %+v passes", f)
		}
	}
}

// Beside a program that takes packets and sends them again, thinkpol's come back as
// Windows' own: they pass to where its links go, and nothing else of Windows' does, nor
// another program's to the same places.
func TestTheWindowsKillSwitchPassesThinkpolsPacketsSentAgain(t *testing.T) {
	const peer, home, stun, relay = "192.0.2.77", "192.168.1.30", "203.0.113.34", "203.0.113.44"
	way := func(from uint16, to string, port uint16) LearnedWay {
		return LearnedWay{From: from, To: netip.AddrPortFrom(netip.MustParseAddr(to), port)}
	}
	relayWay, dnsWay := way(0, relay, 443), way(0, relay, 853)
	relayWay.TCP, dnsWay.TCP = true, true
	learned := []LearnedWay{way(0, stun, 3478), relayWay, dnsWay, way(40001, peer, 50123), way(40001, home, 40002), way(40001, peer, 50124)}
	for _, r := range sentAgain(learned) {
		if len(slices.Compact(slices.SortedFunc(slices.Values(r.to), netip.Prefix.Compare))) != len(r.to) {
			t.Errorf("a filter has an address twice: %v", r.to)
		}
	}
	own := []wfpFlow{
		{to: peer, port: 50123, localPort: 40001}, {to: peer, port: 50124, localPort: 40001}, {to: home, port: 40002, localPort: 40001},
		{to: stun, port: 3478, localPort: 40001}, {to: relay, port: 443, localPort: 51000, tcp: true},
	}
	for _, up := range []KillSwitchRules{{TUN: "thinkpol", Learned: learned}, {Learned: learned}} {
		rules, none := killSwitchFilters(up), killSwitchFilters(KillSwitchRules{TUN: up.TUN})
		var cases []wfpCase
		for _, f := range own {
			f.who = "system"
			cases = append(cases, wfpCase{"sent again", f, true})
			if f.passes(none) {
				t.Errorf("%+v passes without a way there", f)
			}
			f.inbound = true
			cases = append(cases, wfpCase{"begun by the other end", f, false})
			for _, who := range []string{"app", "dnscache"} {
				f.who, f.inbound = who, false
				cases = append(cases, wfpCase{"another program's, " + who, f, false})
			}
		}
		checkFlows(t, "the kill switch", rules, append(cases, []wfpCase{
			{"from another port", wfpFlow{who: "system", to: peer, port: 50123, localPort: 40003}, false},
			{"to another port", wfpFlow{who: "system", to: peer, port: 443, localPort: 40001}, false},
			{"by TCP", wfpFlow{who: "system", to: peer, port: 50123, localPort: 40001, tcp: true}, false},
			{"to elsewhere", wfpFlow{who: "system", to: "203.0.113.80", port: 443, localPort: 51000, tcp: true}, false},
			{"over IPv6", wfpFlow{who: "system", to: "2001:db8::80", port: 443, localPort: 51000, tcp: true}, false},
			{"a lookup", wfpFlow{who: "system", to: stun, port: 53, localPort: 51000}, false},
			{"a lookup over TLS, though a way", wfpFlow{who: "system", to: relay, port: 853, localPort: 51000, tcp: true}, false},
		}...))
	}
}

// A flow must pass both the guard and the kill switch, so neither may stop what the
// other is there to let through.
func TestTheWindowsGuardAndKillSwitchLeaveEachOtherRoom(t *testing.T) {
	entries, direct := addresses(t, "198.51.100.7/32", "2001:db8:e::7/128"), addresses(t, "2001:db8:d::/48")
	around := addresses(t, "198.51.100.7/32", "2001:db8:e::7/128", "2001:db8:d::/48")
	guard := guardFilters(routetable.Exempt{TUN: "thinkpol", Direct: around,
		Overlay: []netip.Prefix{netip.MustParsePrefix("100.64.0.0/24"), netip.MustParsePrefix("fd12:3456:789a::/48")}})
	killSwitch := killSwitchFilters(KillSwitchRules{TUN: "thinkpol", Allow: entries, Direct: direct})
	for _, f := range []wfpFlow{
		{who: "agent", to: "198.51.100.7", port: 443}, {who: "agent", to: "2001:db8:e::7", port: 443}, {who: "agent", to: "192.0.2.53", port: 53},
		{who: "app", tun: true, to: "100.64.0.9", port: 22}, {who: "app", tun: true, to: "2001:db8::80", port: 443},
		{who: "app", to: "2001:db8:d::80", port: 443}, {who: "app", to: "127.0.0.1", port: 80},
		{who: "dhcp", to: "255.255.255.255", port: 67, localPort: 68}, {who: "system", to: "fe80::1", icmp6: 134, inbound: true},
	} {
		if !f.passes(guard) || !f.passes(killSwitch) {
			t.Errorf("%+v: the guard passes it %v, the kill switch %v", f, f.passes(guard), f.passes(killSwitch))
		}
	}
}

// Two countries' lists: no filter has more addresses than Windows was seen to take,
// none is lost, and there is a name for each filter (Windows' half refuses more), with
// as many p2p links as a device may have (learned.Grants).
func TestWindowsTakesACountrySizedSet(t *testing.T) {
	var b lists.Builder
	const n = 25_000
	for i := range uint32(n) {
		v4 := netip.AddrFrom4([4]byte{byte(20 + i>>15), byte(i >> 7), byte(i << 1), 0})
		v6 := netip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, byte(i >> 7), byte(i << 1)})
		if err := errors.Join(b.AddPrefix(netip.PrefixFrom(v4, 24)), b.AddPrefix(netip.PrefixFrom(v6, 48))); err != nil {
			t.Fatal(err)
		}
	}
	direct, _ := b.Build()
	var ways []LearnedWay
	for link := range uint16(32) {
		for a := range byte(8) {
			ways = append(ways, LearnedWay{From: 40000 + link, To: netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 0, 2, a}), 50000+uint16(a)+link)})
		}
	}
	ways = append(ways, LearnedWay{To: netip.MustParseAddrPort("203.0.113.34:3478")}, LearnedWay{TCP: true, To: netip.MustParseAddrPort("203.0.113.44:443")})
	for set, rules := range map[string][]wfpRule{
		"the guard":       guardFilters(routetable.Exempt{TUN: "thinkpol", Direct: direct, Overlay: mustPrefixes("100.64.0.0/24", "fd12:3456:789a::/48")}),
		"the kill switch": killSwitchFilters(KillSwitchRules{TUN: "thinkpol", Allow: addresses(t, "198.51.100.7/32"), Direct: direct, Learned: ways}),
	} {
		filters, held := 0, 0
		for _, r := range rules {
			filters += len(r.layers)
			if len(r.to) > wfpAddresses || len(r.from) > wfpAddresses {
				t.Errorf("%s: %q has %d addresses", set, r.name, len(r.to)+len(r.from))
			}
			if slices.Contains(r.layers, connect6) && !r.block {
				held += len(r.to)
			}
		}
		if filters > wfpSlots {
			t.Errorf("%s has %d filters, and names for %d", set, filters, wfpSlots)
		}
		if held < n {
			t.Errorf("%s lets out %d of %d IPv6 ranges", set, held, n)
		}
	}
}

// The ranges name every address once: none unicast is missed, and no group is in.
func TestNotMulticastIsEverythingElse(t *testing.T) {
	for _, tc := range []struct {
		ps         []netip.Prefix
		all, group string
	}{{notMulticast4, "0.0.0.0/0", "224.0.0.0/4"}, {notMulticast6, "::/0", "ff00::/8"}} {
		size := 0.0
		for _, p := range slices.Concat(tc.ps, []netip.Prefix{netip.MustParsePrefix(tc.group)}) {
			size += 1 / float64(uint64(1)<<p.Bits())
			for _, q := range tc.ps {
				if p != q && p.Overlaps(q) {
					t.Errorf("%v and %v overlap", p, q)
				}
			}
		}
		if size != 1 {
			t.Errorf("%v and %v are %v of %s, want all of it", tc.ps, tc.group, size, tc.all)
		}
	}
}
