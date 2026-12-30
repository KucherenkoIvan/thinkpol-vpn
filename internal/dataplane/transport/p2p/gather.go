package p2p

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const (
	maxObservers = 3 // asked at once
	askTimes     = 3
	// askEvery has the answers awaited for over a second: a machine on the way whose ARP
	// question got lost repeats it after one, and holds all of ours until then.
	askEvery = 500 * time.Millisecond
)

// observing asks how others see an attempt's socket. It is also the camouflage of the
// far end's listener, which passes on what isn't its link's.
type observing struct {
	transport.Drop
	groups [][]Observer
	seen   chan sighting
}

type sighting struct{ by, at netip.AddrPort }

func (t *Transport) newObserving() *observing {
	o := &observing{seen: make(chan sighting, maxObservers)}
	if t.o.Observers == nil {
		return o
	}
	for _, g := range t.o.Observers() {
		if g = slices.DeleteFunc(g, func(ob Observer) bool { return !ob.At().Addr().Is4() }); len(g) > 0 {
			o.groups = append(o.groups, g)
		}
	}
	return o
}

// Datagram takes an observer's answer; anything else is a stranger's.
func (o *observing) Datagram(d []byte, _ net.Addr) {
	for _, g := range o.groups {
		for _, ob := range g {
			if seen, ok := ob.Answer(d); ok {
				select {
				case o.seen <- sighting{ob.At(), seen}:
				default: // nobody waits for it
				}
				return
			}
		}
	}
}

// ask returns the address that s has outside, and the first that an observer on this side
// of the router saw.
func (o *observing) ask(ctx context.Context, s *socket) (outside, inside netip.AddrPort) {
	for _, g := range o.groups {
		silent := g
		for range askTimes {
			n := min(len(silent), maxObservers)
			for _, ob := range silent[:n] {
				// Not one of the far end's addresses: past Allow.
				_ = s.BatchConn.WriteBatch([][]byte{ob.Question()}, net.UDPAddrFromAddrPort(ob.At()))
			}
			silent = slices.Concat(silent[n:], silent[:n]) // a copy: Datagram reads g
			// One that is silent yet may be the one outside.
			for again := time.After(askEvery); again != nil && len(silent) > 0; {
				select {
				case seen := <-o.seen:
					if fromOutside(seen.at.Addr()) {
						return seen.at, inside
					}
					if !inside.IsValid() {
						inside = seen.at
					}
					silent = slices.DeleteFunc(silent, func(ob Observer) bool { return ob.At() == seen.by })
				case <-ctx.Done():
					return netip.AddrPort{}, inside
				case <-again:
					again = nil
				}
			}
		}
	}
	return netip.AddrPort{}, inside
}

// fromOutside is whether ip can be reached from the internet: not where a provider gives its
// customers addresses of its own.
func fromOutside(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !netmap.CGNAT.Contains(ip)
}

// gather returns the addresses the socket may be reached at.
func (t *Transport) gather(ctx context.Context, s *socket, o *observing) []netip.AddrPort {
	n := t.o.Network()
	mapped := make(chan netip.AddrPort, 1)
	go func() {
		if t.o.Router == nil {
			mapped <- netip.AddrPort{}
			return
		}
		mapped <- t.o.Router.Open(ctx, s.ctx, n, s.port())
	}()
	outside, inside := o.ask(ctx, s)
	return offered([]netip.AddrPort{outside, inside, <-mapped, netip.AddrPortFrom(n.Local, s.port())})
}

// offered are the addresses that could be a machine's, the first maxOffered.
func offered(addrs []netip.AddrPort) []netip.AddrPort {
	var out []netip.AddrPort
	for _, a := range addrs {
		a = netip.AddrPortFrom(a.Addr().Unmap(), a.Port())
		ip := a.Addr()
		if len(out) < maxOffered && ip.Is4() && ip.IsGlobalUnicast() && a.Port() != 0 && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}
