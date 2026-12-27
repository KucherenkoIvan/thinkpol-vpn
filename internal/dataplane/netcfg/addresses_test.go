package netcfg

import (
	"net"
	"net/netip"
	"slices"
	"testing"
)

// A host is on the networks of its interfaces that are up with a carrier, not
// on a tunnel's.
func TestTheSubnetsOfAnInterface(t *testing.T) {
	addrs := []net.Addr{
		&net.IPNet{IP: net.IPv4(192, 168, 1, 20), Mask: net.CIDRMask(24, 32)},
		&net.IPNet{IP: net.ParseIP("fd00:1::20"), Mask: net.CIDRMask(64, 128)},
	}
	const on = net.FlagUp | net.FlagRunning | net.FlagBroadcast
	for _, c := range []struct {
		name  string
		flags net.Flags
		want  []netip.Prefix
	}{
		{"Wi-Fi", on, []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("fd00:1::/64")}},
		{"no carrier", net.FlagUp | net.FlagBroadcast, nil},
		{"down", net.FlagBroadcast, nil},
		{"a tunnel", net.FlagUp | net.FlagRunning | net.FlagPointToPoint, nil},
		{"loopback", net.FlagUp | net.FlagRunning | net.FlagLoopback, nil},
	} {
		if got := subnetsOf(c.flags, addrs); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
