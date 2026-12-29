package dns

import (
	"encoding/binary"
	"net/netip"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/miekg/dns"

	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

// Reserved ranges that no network routes and nothing else here uses.
var siteRange4, siteRange6 = siteRangeOf(runtime.GOOS), netip.MustParsePrefix("2001:2::/48")

// siteRangeOf is the range for benchmarks on Windows, which takes no address from 240.0.0.0/4.
func siteRangeOf(goos string) netip.Prefix {
	if goos == "windows" {
		return netip.MustParsePrefix("198.18.0.0/15")
	}
	return netip.MustParsePrefix("240.0.0.0/5")
}

const (
	maxSites = 4096 // about 1 MB
	// Numbers begin where the clock is, one in 20 ms, and are given in turn. So a run gives none
	// again before all the others, and a node that starts again none that an app may still have
	// for another site: for 15 days, and for 22 minutes on Windows, whose range is small.
	siteTick = 20 * time.Millisecond
)

// siteNumbers are as many as half of siteRange4 has: see DirectSite.
var siteNumbers = uint32(1) << (31 - siteRange4.Bits())

// Sites gives a site an address of the node's own, by which a connection says which site it is
// for, though several are at one real address.
type Sites struct {
	mu       sync.Mutex
	last     int64
	byName   map[string]*site
	byNumber map[uint32]*site
}

type site struct {
	name         string
	number       uint32
	real4, real6 netip.Addr
	used         time.Time
}

// SiteRanges are where the addresses are from.
func SiteRanges() []netip.Prefix { return []netip.Prefix{siteRange4, siteRange6} }

// DirectSite is a site's other IPv4 address, in DirectSites: for a computer where direct sites
// have a TUN of their own. Both stand for the site.
func DirectSite(a netip.Addr) netip.Addr {
	b := a.As4()
	binary.BigEndian.PutUint32(b[:], binary.BigEndian.Uint32(b[:])|siteNumbers)
	return netip.AddrFrom4(b)
}

// DirectSites is the upper half of the IPv4 range.
func DirectSites() netip.Prefix {
	return netip.PrefixFrom(DirectSite(siteRange4.Addr()), siteRange4.Bits()+1)
}

// TunnelledSites are the rest of SiteRanges.
func TunnelledSites() []netip.Prefix {
	return []netip.Prefix{netip.PrefixFrom(siteRange4.Addr(), siteRange4.Bits()+1), siteRange6}
}

func IsSite(a netip.Addr) bool { return siteRange4.Contains(a) || siteRange6.Contains(a) }

// At is the site at an address of the node's own, and its real one of the same family; none
// for one that isn't remembered.
func (s *Sites) At(a netip.Addr) (name string, real netip.Addr) {
	b := a.AsSlice()
	number := binary.BigEndian.Uint32(b[len(b)-4:]) % siteNumbers
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.byNumber[number]
	if st == nil {
		return "", netip.Addr{}
	}
	st.used = time.Now()
	if a.Is4() {
		return st.name, st.real4
	}
	return st.name, st.real6
}

// Each has f get every address given, with the real one that it stands for now.
func (s *Sites) Each(f func(name string, site, real netip.Addr)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, st := range s.byName {
		for _, real := range []netip.Addr{st.real4, st.real6} {
			if real.IsValid() {
				f(st.name, st.address(real.Is4()), real)
			}
		}
	}
}

func (st *site) address(v4 bool) netip.Addr {
	if v4 {
		b := siteRange4.Addr().As4()
		binary.BigEndian.PutUint32(b[:], binary.BigEndian.Uint32(b[:])|st.number)
		return netip.AddrFrom4(b)
	}
	b := siteRange6.Addr().As16()
	binary.BigEndian.PutUint32(b[12:], st.number)
	return netip.AddrFrom16(b)
}

// Forget has no address given so far mean a site, now or later.
func (s *Sites) Forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byName, s.byNumber = nil, nil
}

// Address is of real's family.
func (s *Sites) Address(name string, real netip.Addr) netip.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.byName[name]
	if st == nil {
		st = s.add(name)
	}
	st.used = time.Now()
	if real.Is4() {
		st.real4 = real
	} else {
		st.real6 = real
	}
	return st.address(real.Is4())
}

// add holds mu.
func (s *Sites) add(name string) *site {
	if s.byName == nil {
		s.byName, s.byNumber = map[string]*site{}, map[uint32]*site{}
	}
	if len(s.byName) >= maxSites {
		var oldest *site
		for _, st := range s.byName {
			if oldest == nil || st.used.Before(oldest.used) {
				oldest = st
			}
		}
		delete(s.byName, oldest.name)
		delete(s.byNumber, oldest.number)
	}
	st := &site{name: name}
	if s.last == 0 {
		s.last = time.Now().UnixNano() / int64(siteTick)
	}
	for {
		s.last++
		st.number = uint32(s.last % int64(siteNumbers))
		// Not the first two, the network's and the TUN's, nor the last, its broadcast one.
		if s.byNumber[st.number] == nil && st.number > 1 && st.number < siteNumbers-1 {
			break
		}
	}
	s.byName[name], s.byNumber[st.number] = st, st
	return st
}

// siteAnswer has the site's address in place of the real ones in m. What names addresses
// otherwise, HTTPS records with their hints, says that there is nothing.
//
// An answer of nothing but addresses that the overlay's peers or the rules for local networks
// decide stays as it is: a rule for a name opens neither. Beside another they are left out.
func (s *Server) siteAnswer(cfg *Config, req, m *dns.Msg, name string) *dns.Msg {
	q := req.Question[0]
	switch q.Qtype {
	case dns.TypeHTTPS, dns.TypeSVCB, dns.TypeANY:
		if m.Rcode == dns.RcodeSuccess {
			return reply(req, dns.RcodeSuccess)
		}
		return m
	case dns.TypeA, dns.TypeAAAA:
	default:
		return m
	}
	var real netip.Addr
	for _, rr := range m.Answer {
		var a netip.Addr
		switch rr := rr.(type) {
		case *dns.A:
			a, _ = netip.AddrFromSlice(rr.A)
			a = a.Unmap()
		case *dns.AAAA:
			a, _ = netip.AddrFromSlice(rr.AAAA)
		default:
			continue
		}
		if IsSite(a) || a.Is4In6() {
			return reply(req, dns.RcodeServerFailure)
		}
		if real.IsValid() || !a.IsGlobalUnicast() || a.Is4() != (q.Qtype == dns.TypeA) || lists.Local().Contains(a) ||
			slices.ContainsFunc(cfg.Overlay, func(p netip.Prefix) bool { return p.Contains(a) }) {
			continue
		}
		real = a
	}
	if !real.IsValid() {
		return m
	}
	a := s.opts.Sites.Address(name, real)
	out := reply(req, dns.RcodeSuccess)
	if !a.IsValid() {
		return out
	}
	hdr := dns.RR_Header{Name: q.Name, Rrtype: q.Qtype, Class: dns.ClassINET}
	if a.Is4() {
		out.Answer = []dns.RR{&dns.A{Hdr: hdr, A: a.AsSlice()}}
	} else {
		out.Answer = []dns.RR{&dns.AAAA{Hdr: hdr, AAAA: a.AsSlice()}}
	}
	return out
}
