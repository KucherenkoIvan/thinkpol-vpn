package android

import (
	"net/netip"
	"sync"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packet"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// maxSiteFlows is about 1 MB. One more takes the place of the longest unused.
const maxSiteFlows = 2048

// siteFlows are the connections to sites that go into the tunnel: a packet gets the site's
// real address on the way out, and an answer the address that the app knows. They outlive a
// VPN, as the apps' connections do. A packet in fragments and an ICMP error have no ports:
// those of a site are dropped.
type siteFlows struct {
	mu sync.Mutex
	// known has each by the app's packets as they come, and as they leave: site addresses
	// are never real ones.
	known map[packet.Flow]*siteFlow
}

type siteFlow struct {
	ipstack.Target
	in, out packet.Flow
	way     netmap.Action
	used    time.Time
}

// route is false for what the engine doesn't get. site is whether the packet is for one: it
// has the real address then, and goes way.
func (s *siteFlows) route(o *direct, p []byte) (way netmap.Action, site, ok bool) {
	_, dst, _ := packet.Addresses(p)
	f, flags, known := packet.FlowOf(p)
	if !known {
		f, known = packet.PingOf(p, false)
	}
	if !dns.IsSite(dst) {
		// Not this phone itself, as an app that is bound to the TUN could ask for.
		if dst.IsGlobalUnicast() && o.Take(p) {
			return way, false, false
		}
		s.mu.Lock()
		taken := known && s.taken(f)
		s.mu.Unlock()
		if taken {
			o.Refuse(p)
			return way, false, false
		}
		return way, false, true
	}
	if !known {
		return way, true, false
	}
	s.mu.Lock()
	e := s.known[f]
	s.mu.Unlock()
	now := time.Now()
	if e == nil || f.Protocol == packet.TCP && flags == packet.SYN || f.Protocol != packet.TCP && now.Sub(e.used) > ipstack.UnusedFor {
		if e = s.open(o, f, flags, p); e == nil {
			return way, true, false
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e.used = now
	readdress(p, f.Protocol, e.At, false)
	return e.way, true, true
}

// open is nil where the packet has gone direct, or nowhere: a TCP one that opens nothing is
// of a connection that went another way, or that is forgotten.
func (s *siteFlows) open(o *direct, f packet.Flow, flags byte, p []byte) *siteFlow {
	if f.Protocol != packet.TCP && o.Take(p) {
		return nil
	}
	e := s.add(o, f, flags)
	if e == nil {
		o.Refuse(p)
	}
	return e
}

// add holds mu while it asks for the way, so that change finds each that went by the rules of
// before.
func (s *siteFlows) add(o *direct, f packet.Flow, flags byte) *siteFlow {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forget(s.known[f])
	if f.Protocol == packet.TCP && flags != packet.SYN {
		return nil
	}
	e := &siteFlow{in: f, used: time.Now()}
	e.Target, e.way = o.wayTo(f.To.Addr())
	e.out = packet.Flow{Protocol: f.Protocol, From: f.From, To: netip.AddrPortFrom(e.At, f.To.Port())}
	if e.way.Kind != netmap.ActionChain || s.taken(e.out) {
		return nil
	}
	s.forget(s.known[e.out])
	if len(s.known) >= 2*maxSiteFlows {
		var last *siteFlow
		for _, x := range s.known {
			if last == nil || x.used.Before(last.used) {
				last = x
			}
		}
		s.forget(last)
	}
	if s.known == nil {
		s.known = map[packet.Flow]*siteFlow{}
	}
	s.known[e.in], s.known[e.out] = e, e
	return e
}

// taken is whether out is the way of a connection to a site already: one port of the phone,
// to two sites at one real address, whose answers couldn't be told apart. It holds mu.
func (s *siteFlows) taken(out packet.Flow) bool {
	e := s.known[out]
	return e != nil && time.Since(e.used) < ipstack.UnusedFor
}

// forget holds mu.
func (s *siteFlows) forget(e *siteFlow) {
	if e != nil {
		delete(s.known, e.in)
		delete(s.known, e.out)
	}
}

// change forgets what goes another way now.
func (s *siteFlows) change(w ways) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.known {
		if w.site == nil || w.site(e.Name, e.At) != e.way {
			s.forget(e)
		}
	}
}

// answer gives an answer from the tunnel the address that the app knows.
func (s *siteFlows) answer(p []byte) {
	f, _, ok := packet.FlowOf(p)
	f.From, f.To = f.To, f.From
	if !ok {
		if f, ok = packet.PingOf(p, true); !ok {
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.known[f]; e != nil {
		e.used = time.Now()
		readdress(p, f.Protocol, e.in.To.Addr(), true)
	}
}

// readdress is for a packet whose flow is known.
func readdress(p []byte, protocol byte, to netip.Addr, source bool) {
	src, dst, _ := packet.Addresses(p)
	old := dst
	if source {
		old = src
	}
	was, is := tcpip.AddrFromSlice(old.AsSlice()), tcpip.AddrFromSlice(to.AsSlice())
	switch ip := p[packet.HeadOf(p):]; {
	case protocol == packet.TCP && len(ip) >= header.TCPMinimumSize:
		header.TCP(ip).UpdateChecksumPseudoHeaderAddress(was, is, true)
	case protocol == packet.UDP && len(ip) >= header.UDPMinimumSize && header.UDP(ip).Checksum() != 0:
		udp := header.UDP(ip)
		udp.UpdateChecksumPseudoHeaderAddress(was, is, true)
		if udp.Checksum() == 0 { // which says that there is none
			udp.SetChecksum(0xffff)
		}
	case protocol == packet.ICMP6:
		header.ICMPv6(ip).UpdateChecksumPseudoHeaderAddress(was, is)
	}
	switch {
	case old.Is4() && source:
		header.IPv4(p).SetSourceAddressWithChecksumUpdate(is)
	case old.Is4():
		header.IPv4(p).SetDestinationAddressWithChecksumUpdate(is)
	case source:
		header.IPv6(p).SetSourceAddress(is)
	default:
		header.IPv6(p).SetDestinationAddress(is)
	}
}
