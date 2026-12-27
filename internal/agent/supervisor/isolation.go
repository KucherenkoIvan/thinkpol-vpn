package supervisor

import (
	"net/netip"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/learned"
)

// egressBlocked are destinations no space reaches through the root namespace unless
// Options.EgressAllowed names them: what is never routed to the internet, the
// link-local networks, the cloud metadata services (credentials and the node's own
// configuration live there), and the private networks a provider may run behind the
// node.
var egressBlocked = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/3"),
	netip.MustParsePrefix("::/127"),
	netip.MustParsePrefix("::ffff:0:0/96"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

// EgressNotWorthAllowing says whether the refusal hint must not suggest opening addr
// with server.egress.private_prefixes. The node's owner may still allow it.
func EgressNotWorthAllowing(addr netip.Addr) bool { return learned.NeverAMachine(addr) }

// EgressRefused says whether the egress refuses addr to the spaces. It doesn't cover
// the transit ranges, which are refused besides these.
func EgressRefused(addr netip.Addr, allowed []netip.Prefix) bool {
	if addr.Zone() != "" {
		// A zoned address is scoped to a link of the host's, never a
		// destination through the uplink.
		return true
	}
	for _, p := range allowed {
		if p.Contains(addr) {
			return false
		}
	}
	for _, p := range egressBlocked {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}
