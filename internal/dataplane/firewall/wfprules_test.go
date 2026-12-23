//go:build darwin || windows || (linux && !android)

package firewall

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/lists"
)

// wfpFlow is what Windows knows of a flow when it asks.
type wfpFlow struct {
	who     string // "agent", "dnscache" or any other program
	tun     bool   // it leaves or arrives by the TUN, not the network card
	to      string // the other end; loopback is told by it
	port    uint16
	icmp    bool // neighbour discovery
	inbound bool
}

func (f wfpFlow) passes(rules []wfpRule) bool {
	to := netip.MustParseAddr(f.to)
	layer := connect4
	if to.Is6() {
		layer++
	}
	if f.inbound {
		layer += accept4 - connect4
	}
	for _, r := range rules {
		if slices.Contains(r.layers, layer) &&
			(!r.loopback || to.IsLoopback()) && (!r.agent || f.who == "agent") && (!r.dnsClient || f.who == "dnscache") &&
			(!r.tun || f.tun) && (!r.neighbours || f.icmp) && (r.ports == nil || slices.Contains(r.ports, f.port)) &&
			(len(r.to) == 0 || slices.ContainsFunc(r.to, func(p netip.Prefix) bool { return p.Contains(to) })) {
			return !r.block
		}
	}
	return true
}

func TestWindowsGuardLetsOutOnlyWhatMayGoAroundTheTunnel(t *testing.T) {
	var b lists.Builder
	for _, p := range []string{"192.0.2.0/24", "2001:db8:d::/48", "fc00::/7"} {
		if err := b.AddPrefix(netip.MustParsePrefix(p)); err != nil {
			t.Fatal(err)
		}
	}
	direct, _ := b.Build()
	rules := wfpRules(routetable.Exempt{TUN: "thinkpol", Direct: direct,
		Overlay:   []netip.Prefix{netip.MustParsePrefix("100.64.0.0/24"), netip.MustParsePrefix("fd12:3456:789a::/48")},
		Upstreams: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53")}})
	for _, tc := range []struct {
		what   string
		f      wfpFlow
		passes bool
	}{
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
		{"a neighbour's question", wfpFlow{who: "system", to: "2001:db8::1", icmp: true, inbound: true}, true},
		{"IPv4", wfpFlow{who: "app", to: "203.0.113.80", port: 443}, true},

		{"a peer past the tunnel", wfpFlow{who: "app", to: "100.64.0.9", port: 22}, false},
		{"a peer past the tunnel over IPv6, though direct", wfpFlow{who: "app", to: "fd12:3456:789a::9", port: 22}, false},
		{"a lease from a server in the space's range", wfpFlow{who: "app", to: "100.64.0.1", port: 67, inbound: true}, true},
	} {
		if got := tc.f.passes(rules); got != tc.passes {
			t.Errorf("%s: passes %v, want %v", tc.what, got, tc.passes)
		}
	}
	// Before the first map there may be no overlay: no rule for it, rather than
	// one that takes everything.
	if f := (wfpFlow{who: "app", to: "203.0.113.80", port: 443}); !f.passes(wfpRules(routetable.Exempt{TUN: "thinkpol"})) {
		t.Error("without an overlay IPv4 is refused")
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
