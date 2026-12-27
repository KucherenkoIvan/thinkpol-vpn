package supervisor

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"time"
)

// What a worker's direct ways may open (transport direct). A link holds its grant, so
// maxGrants bounds the space's direct links too.
const (
	maxGrants     = 32
	maxGrantAddrs = 8
	// After grantBurst grants there is one each grantEvery.
	grantBurst = 32
	grantEvery = 2 * time.Second
)

var errGrantLimit = errors.New("supervisor: too many direct ways, or too often")

// CheckLearned refuses an address learned from a peer, for a machine with the networks
// own (its space's and AttachedNetworks).
func CheckLearned(to netip.AddrPort, own []netip.Prefix) error {
	switch a := to.Addr(); {
	case !a.Is4():
		return fmt.Errorf("%v is no IPv4 address", a)
	case to.Port() < 1024:
		return fmt.Errorf("port %d is below 1024", to.Port())
	case EgressNotWorthAllowing(a):
		return fmt.Errorf("%v is never a machine behind a router", a)
	case slices.ContainsFunc(own, func(p netip.Prefix) bool { return p.Contains(a) }):
		return fmt.Errorf("%v is in one of the space's or this machine's networks", a)
	}
	return nil
}

// AttachedNetworks are those of the interfaces' addresses.
func AttachedNetworks() ([]netip.Prefix, error) {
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
				out = append(out, p.Masked())
			}
		}
	}
	return out, nil
}

// grants are what one worker process holds.
type grants struct {
	open   map[uint64][]Dial
	tokens float64
	last   time.Time
}

func newGrants(now time.Time) *grants {
	return &grants{open: map[uint64][]Dial{}, tokens: grantBurst, last: now}
}

func (g *grants) take(now time.Time, id uint64, from uint16, to []netip.AddrPort, own []netip.Prefix) error {
	if _, dup := g.open[id]; dup || from == 0 || len(to) == 0 || len(to) > maxGrantAddrs {
		return errors.New("supervisor: malformed grant")
	}
	g.tokens = min(grantBurst, g.tokens+now.Sub(g.last).Seconds()/grantEvery.Seconds())
	g.last = now
	if g.tokens < 1 || len(g.open) >= maxGrants {
		return errGrantLimit
	}
	g.tokens--
	dials := make([]Dial, len(to))
	for i, a := range to {
		if err := CheckLearned(a, own); err != nil {
			return fmt.Errorf("supervisor: %w", err)
		}
		dials[i] = Dial{Address: a, Network: "udp", From: from}
	}
	g.open[id] = dials
	return nil
}

func (g *grants) dials() []Dial {
	if g == nil {
		return nil
	}
	var out []Dial
	for _, d := range g.open {
		out = append(out, d...)
	}
	return out
}
