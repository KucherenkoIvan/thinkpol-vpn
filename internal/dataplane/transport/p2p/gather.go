package p2p

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

const (
	maxObservers = 3 // asked at once
	askTimes     = 3
	// askEvery has the answers awaited for over a second: a router on the way that lost its
	// question for the next one's address (ARP) holds all of them until it repeats that.
	askEvery = 500 * time.Millisecond
)

// observing asks how others see an attempt's socket. It is also the camouflage of the
// far end's listener, which passes on what isn't its link's.
type observing struct {
	transport.Drop
	groups [][]Observer
	seen   chan netip.AddrPort
}

func (t *Transport) newObserving() *observing {
	o := &observing{seen: make(chan netip.AddrPort, 1)}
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
				case o.seen <- seen:
				default: // one is enough
				}
				return
			}
		}
	}
}

func (o *observing) ask(ctx context.Context, s *socket) netip.AddrPort {
	for _, g := range o.groups {
		for i := range askTimes {
			for j := range min(len(g), maxObservers) {
				ob := g[(i*maxObservers+j)%len(g)]
				// Not one of the far end's addresses: past Allow.
				_ = s.BatchConn.WriteBatch([][]byte{ob.Question()}, net.UDPAddrFromAddrPort(ob.At()))
			}
			select {
			case seen := <-o.seen:
				return seen
			case <-ctx.Done():
				return netip.AddrPort{}
			case <-time.After(askEvery):
			}
		}
	}
	return netip.AddrPort{}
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
	seen := o.ask(ctx, s)
	return offered([]netip.AddrPort{seen, <-mapped, netip.AddrPortFrom(n.Local, s.port())})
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
