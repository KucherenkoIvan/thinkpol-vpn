package supervisor

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/learned"
)

// Public destinations pass the egress: only private, link-local and
// provider ranges are refused.
func TestPublicDestinationsPassTheEgress(t *testing.T) {
	for _, a := range []string{"192.0.2.53", "198.51.100.1", "2001:db8::53"} {
		if EgressRefused(netip.MustParseAddr(a), nil) {
			t.Errorf("%s refused", a)
		}
	}
}

// Private, link-local and metadata destinations are refused, the same
// ones the space_out chain drops, unless EgressAllowed names them; a
// zoned address is scoped to a link of the host's, and is refused.
func TestTheEgressRefusesWhatTheIsolationDropsUnlessAllowed(t *testing.T) {
	for _, a := range []string{
		"10.0.0.53", "192.168.1.53", "172.16.0.53", "100.100.100.200", "168.63.129.16",
		"169.254.169.254", "127.0.0.53", "224.0.0.1", "::ffff:192.0.2.1", "fd00::53", "fe80::1", "ff02::1",
		"fe80::1%eth0",
	} {
		if !EgressRefused(netip.MustParseAddr(a), nil) {
			t.Errorf("%s not refused", a)
		}
	}
	allowed := []netip.Prefix{netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("fd00:ec2::/64")}
	if EgressRefused(netip.MustParseAddr("192.168.1.53"), allowed) {
		t.Errorf("an allowed prefix refused")
	}
	if EgressRefused(netip.MustParseAddr("fd00:ec2::254"), allowed) {
		t.Errorf("an allowed prefix refused")
	}
	if !EgressRefused(netip.MustParseAddr("10.0.0.53"), allowed) {
		t.Errorf("outside the allowed prefix not refused")
	}
	if !EgressRefused(netip.MustParseAddr("fd00::53"), allowed) {
		t.Errorf("another blocked range not refused")
	}
	if !EgressRefused(netip.MustParseAddr("fe80::1%eth0"), allowed) {
		t.Errorf("a zoned address not refused")
	}
}

// The addresses the refusal hint never suggests opening with
// server.egress.private_prefixes: the metadata services (each routed its own way, none
// of them link-local), the never-routable ranges, and the local ones.
// Nothing stops a node's owner from allowing any of them anyway; the test
// only pins what the hint suggests. A private network stays openable by
// server.egress.private_prefixes.
func TestEgressNotWorthAllowing(t *testing.T) {
	for _, a := range []string{
		"fd00:ec2::254", "168.63.129.16", "100.100.100.200",
		"0.0.0.0", "0.0.0.53", "240.0.0.1",
		"169.254.169.254", "127.0.0.1", "::1", "fe80::1", "ff02::1", "::",
		"fe80::1%eth0",
		// IPv4-mapped forms of the same addresses.
		"::ffff:168.63.129.16", "::ffff:169.254.169.254", "::ffff:127.0.0.1", "::ffff:240.0.0.1",
		// A zoned address stays never-suggested with its zone kept
		// (Unmap would drop it and leave the mapped form hint-able).
		"::ffff:192.0.2.1%eth0", "::ffff:169.254.169.254%eth0",
	} {
		if !EgressNotWorthAllowing(netip.MustParseAddr(a)) {
			t.Errorf("the hint suggests opening %s", a)
		}
	}
	for _, a := range []string{
		"192.168.1.53", "10.0.0.53", "fd00::53", "192.0.2.53",
		// The shared address space besides the metadata service in it
		// stays hint-able (widening 100.100.100.200 to 100.64.0.0/10
		// would fail these), and so does a mapped private network.
		"100.64.1.53", "::ffff:192.168.1.53",
	} {
		if EgressNotWorthAllowing(netip.MustParseAddr(a)) {
			t.Errorf("%s not worth allowing", a)
		}
	}
}

// Every range the check names sits inside a blocked prefix, so narrowing
// a blocked prefix (the metadata service's around it included) fails
// this test.
func TestEgressNotWorthAllowingStaysInsideTheBlockedRanges(t *testing.T) {
	for _, p := range learned.Never {
		if inside := slices.ContainsFunc(egressBlocked, func(b netip.Prefix) bool { return b.Bits() <= p.Bits() && b.Contains(p.Addr()) }); !inside {
			t.Errorf("%s is not inside egressBlocked", p)
		}
	}
}
