package routetable

import (
	"context"
	"errors"
	"net/netip"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/lists"
)

// Guard is the firewall half of enforcement: it refuses on the physical
// interfaces what routing can't keep in the tunnel. A fresh Guard's Close
// removes what a crashed run's left (Clear).
type Guard interface {
	// Apply of what is in place again checks it is still whole. An error
	// wrapping ErrGuardUnsupported says the OS can't hold it at all.
	Apply(ctx context.Context, e Exempt) error
	// Watch signals when the guard may have been removed or changed from
	// outside (a firewall reload), until ctx ends.
	Watch(ctx context.Context) (<-chan struct{}, error)
	// Close may be called again after a failure.
	Close() error
}

// ErrGuardUnsupported: no nf_tables in the kernel, or no pfctl. Terminal for
// the Enforcer.
var ErrGuardUnsupported = errors.New("routetable: the OS can't hold the leak guard")

// Exempt is what the leak guard lets out of every interface but the TUN and
// loopback; any other IPv6 packet a process of the device sends there is
// refused. The guard is for what routing can't confine: sockets bound to an
// interface (`ping -I eth0`, connectivity checks, per-link DNS), and other
// software's routes or tables.
type Exempt struct {
	TUN string
	// Mark is the links' socket mark; zero is none, and macOS, without socket
	// marks, ignores it.
	Mark uint32
	// Direct holds the direct destinations and the links' endpoints. Only its
	// IPv6 part counts; IPv4 is the kill switch's.
	Direct *lists.Set
	// Upstreams are the direct DNS upstreams, for an OS without socket marks:
	// macOS's pf exempts DNS to them, no more.
	Upstreams []netip.AddrPort
}

func (e Exempt) Equal(o Exempt) bool {
	return e.TUN == o.TUN && e.Mark == o.Mark && e.Direct.Equal(o.Direct) &&
		slices.Equal(upstreams(e.Upstreams), upstreams(o.Upstreams))
}

// LinkScoped are the IPv6 destinations that never leave the link, which IPv6
// needs to work at all (neighbour discovery, router solicitations, DHCPv6,
// MLD).
var LinkScoped = []netip.Prefix{
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff02::/16"),
}

// Ranges6 includes LinkScoped.
func (e Exempt) Ranges6() []lists.Range {
	var b lists.Builder
	b.AddSet(e.Direct)
	for _, p := range LinkScoped {
		_ = b.AddPrefix(p) // valid, and outside ::ffff:0:0/96
	}
	s, _ := b.Build()
	var out []lists.Range
	for _, r := range s.Ranges() {
		if r.First.Is6() {
			out = append(out, r)
		}
	}
	return out
}

// GuardFor lets out exactly what the table throws, the marked sockets, and the
// direct DNS upstreams the table routes: one source for both.
func GuardFor(w Want) Exempt {
	var b lists.Builder
	b.AddSet(w.Direct)
	for _, a := range bypass(w.Bypass) {
		_ = b.AddPrefix(netip.PrefixFrom(a, a.BitLen())) // an IPv4-mapped endpoint was unmapped
	}
	direct, _ := b.Build()
	return Exempt{TUN: w.TUN, Mark: Mark, Direct: direct, Upstreams: upstreams(w.Upstreams)}
}
