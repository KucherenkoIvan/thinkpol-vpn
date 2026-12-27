package direct

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
)

const (
	maxObservers = 3
	askTimes     = 3
	askEvery     = 300 * time.Millisecond
)

// observing is the question to our own servers: how do you see this socket? It is
// also the camouflage of the far end's listener, which passes on what isn't its
// link's.
type observing struct {
	transport.Drop
	askers []*udp.Asker
	at     []netip.AddrPort
	seen   chan netip.AddrPort
}

func (t *Transport) newObserving() *observing {
	o := &observing{seen: make(chan netip.AddrPort, 1)}
	if t.o.Observers == nil {
		return o
	}
	for _, ob := range t.o.Observers() {
		at, err := netip.ParseAddrPort(ob.Address)
		if err == nil && at.Addr().Unmap().Is4() && len(o.askers) < maxObservers {
			o.askers = append(o.askers, t.udp.NewAsker(ob.Config.Credential))
			o.at = append(o.at, netip.AddrPortFrom(at.Addr().Unmap(), at.Port()))
		}
	}
	return o
}

// Datagram takes an observer's answer; anything else is a stranger's.
func (o *observing) Datagram(d []byte, _ net.Addr) {
	for _, a := range o.askers {
		if to, seen, _ := a.Answer(d); to.IsValid() {
			select {
			case o.seen <- seen:
			default: // one is enough
			}
			return
		}
	}
}

func (o *observing) ask(ctx context.Context, s *socket) (netip.AddrPort, bool) {
	if len(o.askers) == 0 {
		return netip.AddrPort{}, false
	}
	for range askTimes {
		for i, a := range o.askers {
			// Not one of the far end's addresses: past Allow.
			_ = s.BatchConn.WriteBatch([][]byte{a.Question(o.at[i])}, net.UDPAddrFromAddrPort(o.at[i]))
		}
		select {
		case seen := <-o.seen:
			return seen, true
		case <-ctx.Done():
			return netip.AddrPort{}, false
		case <-time.After(askEvery):
		}
	}
	return netip.AddrPort{}, false
}

// gather returns the addresses the socket may be reached at.
func (t *Transport) gather(ctx context.Context, s *socket, o *observing) []netip.AddrPort {
	n := t.o.Network()
	mapped := make(chan netip.AddrPort, 1)
	go func() { mapped <- t.mapPort(ctx, s, n) }()
	seen, _ := o.ask(ctx, s)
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
