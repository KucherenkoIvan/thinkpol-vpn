package supervisor

import (
	"cmp"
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

// CheckLearned refuses an address learned from a peer, for a machine that keeps its ways
// out of own: a server its space's networks and AttachedNetworks.
func CheckLearned(to netip.AddrPort, own []netip.Prefix) error {
	switch a := to.Addr(); {
	case !a.Is4():
		return fmt.Errorf("%v is no IPv4 address", a)
	case to.Port() < 1024:
		return fmt.Errorf("port %d is below 1024", to.Port())
	case EgressNotWorthAllowing(a):
		return fmt.Errorf("%v is never a machine behind a router", a)
	case slices.ContainsFunc(own, func(p netip.Prefix) bool { return p.Contains(a) }):
		return fmt.Errorf("%v is the space's or this machine's own", a)
	}
	return nil
}

// Learned are those of to that CheckLearned doesn't refuse; without any it fails.
func Learned(to []netip.AddrPort, own []netip.Prefix) (ok []netip.AddrPort, err error) {
	for _, a := range to {
		if why := CheckLearned(a, own); why != nil {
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

// AttachedNetworks are the interfaces' addresses, with their networks' lengths.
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
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// Grants are what one worker process holds, or a device. The caller locks them.
type Grants struct {
	open   map[uint64][]Dial
	tokens float64
	last   time.Time
}

func NewGrants(now time.Time) *Grants {
	return &Grants{open: map[uint64][]Dial{}, tokens: grantBurst, last: now}
}

// Take grants what of to Learned leaves: a list that a peer made has addresses of its
// own networks too, which may be this machine's.
func (g *Grants) Take(now time.Time, id uint64, from uint16, to []netip.AddrPort, own []netip.Prefix) error {
	if _, dup := g.open[id]; dup || from == 0 || len(to) == 0 || len(to) > maxGrantAddrs {
		return errors.New("supervisor: malformed grant")
	}
	g.tokens = min(grantBurst, g.tokens+now.Sub(g.last).Seconds()/grantEvery.Seconds())
	g.last = now
	if g.tokens < 1 || len(g.open) >= maxGrants {
		return errGrantLimit
	}
	g.tokens--
	to, err := Learned(to, own)
	if err != nil {
		return fmt.Errorf("supervisor: %w", err)
	}
	dials := make([]Dial, len(to))
	for i, a := range to {
		dials[i] = Dial{Address: a, Network: "udp", From: from}
	}
	g.open[id] = dials
	return nil
}

// Drop reports whether id was held.
func (g *Grants) Drop(id uint64) bool {
	_, held := g.open[id]
	delete(g.open, id)
	return held
}

// Dials are sorted.
func (g *Grants) Dials() []Dial {
	if g == nil {
		return nil
	}
	var out []Dial
	for _, d := range g.open {
		out = append(out, d...)
	}
	slices.SortFunc(out, func(a, b Dial) int {
		return cmp.Or(cmp.Compare(a.From, b.From), a.Address.Compare(b.Address))
	})
	return out
}
