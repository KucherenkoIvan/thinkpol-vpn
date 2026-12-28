// Package learned is where a node may send to that it knows of only from a peer: the
// rule for such an address, and how many a device or a server's worker process may have
// open at once (transport p2p).
//
//archcheck:ports-only a device's p2p links and a server's supervisor hold to one rule
package learned

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"time"
)

// A p2p link holds its grant, so maxGrants bounds the space's p2p links too.
const (
	maxGrants     = 32
	maxGrantAddrs = 8
	// After grantBurst grants there is one each grantEvery.
	grantBurst = 32
	grantEvery = 2 * time.Second
)

var errGrantLimit = errors.New("learned: too many p2p links, or too often")

// Never are never a machine behind a router: the cloud metadata services (AWS's
// fd00:ec2::254, Azure's 168.63.129.16, Alibaba's 100.100.100.200), whose credentials no
// space should read by any route, and never-routable ranges.
var Never = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.100.100.200/32"),
	netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("fd00:ec2::254/128"),
}

// NeverAMachine says whether addr is in Never or local.
func NeverAMachine(addr netip.Addr) bool {
	if addr.Zone() != "" {
		// Before Unmap, which drops the zone.
		return true
	}
	addr = addr.Unmap() // an IPv4-mapped form of one of these is the same address
	return addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsMulticast() || addr.IsUnspecified() ||
		slices.ContainsFunc(Never, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// Check refuses an address learned from a peer, for a machine that keeps its ways out of
// own: a server its space's networks and Attached.
func Check(to netip.AddrPort, own []netip.Prefix) error {
	switch a := to.Addr(); {
	case !a.Is4():
		return fmt.Errorf("%v is no IPv4 address", a)
	case to.Port() < 1024:
		return fmt.Errorf("port %d is below 1024", to.Port())
	case NeverAMachine(a):
		return fmt.Errorf("%v is never a machine behind a router", a)
	case slices.ContainsFunc(own, func(p netip.Prefix) bool { return p.Contains(a) }):
		return fmt.Errorf("%v is the space's or this machine's own", a)
	}
	return nil
}

// Usable are those of to that Check doesn't refuse; without any it fails.
func Usable(to []netip.AddrPort, own []netip.Prefix) (ok []netip.AddrPort, err error) {
	for _, a := range to {
		if why := Check(a, own); why != nil {
			err = why
			continue
		}
		ok = append(ok, a)
	}
	if len(ok) > 0 {
		return ok, nil
	}
	return nil, err
}

// Attached are the interfaces' addresses, with their networks' lengths.
func Attached() ([]netip.Prefix, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var out []netip.Prefix
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			ip, _ := netip.AddrFromSlice(n.IP)
			ones, _ := n.Mask.Size()
			if p := netip.PrefixFrom(ip.Unmap(), ones); p.IsValid() {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// Way is from a port of this machine's to an address learned from a peer, by UDP, or to
// one that the map has outside the space.
type Way struct {
	TCP  bool
	From uint16 // 0 is any
	To   netip.AddrPort
}

// Grants are what one worker process holds, or a device. The caller locks them.
type Grants struct {
	open   map[uint64][]Way
	tokens float64
	last   time.Time
}

func NewGrants(now time.Time) *Grants {
	return &Grants{open: map[uint64][]Way{}, tokens: grantBurst, last: now}
}

// Take grants what of to Usable leaves: a list that a peer made has addresses of its
// own networks too, which may be this machine's.
func (g *Grants) Take(now time.Time, id uint64, from uint16, to []netip.AddrPort, own []netip.Prefix) error {
	if _, dup := g.open[id]; dup || from == 0 || len(to) == 0 || len(to) > maxGrantAddrs {
		return errors.New("learned: malformed grant")
	}
	g.tokens = min(grantBurst, g.tokens+now.Sub(g.last).Seconds()/grantEvery.Seconds())
	g.last = now
	if g.tokens < 1 || len(g.open) >= maxGrants {
		return errGrantLimit
	}
	g.tokens--
	to, err := Usable(to, own)
	if err != nil {
		return fmt.Errorf("learned: %w", err)
	}
	ways := make([]Way, len(to))
	for i, a := range to {
		ways[i] = Way{From: from, To: a}
	}
	g.open[id] = ways
	return nil
}

// Drop reports whether id was held.
func (g *Grants) Drop(id uint64) bool {
	_, held := g.open[id]
	delete(g.open, id)
	return held
}

// Ways are sorted.
func (g *Grants) Ways() []Way {
	if g == nil {
		return nil
	}
	var out []Way
	for _, w := range g.open {
		out = append(out, w...)
	}
	slices.SortFunc(out, func(a, b Way) int { return cmp.Or(cmp.Compare(a.From, b.From), a.To.Compare(b.To)) })
	return out
}
