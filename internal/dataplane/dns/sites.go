package dns

import (
	"encoding/binary"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/miekg/dns"

	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

// Reserved ranges that no network routes and nothing else here uses.
var siteRange4, siteRange6 = netip.MustParsePrefix("240.0.0.0/5"), netip.MustParsePrefix("2001:2::/48")

const (
	maxSites = 4096 // about 1 MB
	// siteTTL is how long an app may hold on to an address that leads nowhere once the
	// node is off.
	siteTTL = 30
	// Numbers follow the clock, one in 10 ms, so that a node that starts again gives none
	// that an app still has for another site. They repeat after 15 days.
	siteTick    = 10 * time.Millisecond
	siteNumbers = 1 << 27
)

// Sites gives a site an address of the node's own, by which a connection says which site it is
// for, though several are at one real address. Its zero value remembers none.
type Sites struct {
	mu       sync.Mutex
	on       bool
	last     int64
	byName   map[string]*site
	byNumber map[uint32]*site
}

type site struct {
	name         string
	number       uint32
	real4, real6 []netip.Addr
	used         time.Time
}

// SiteRanges are where the addresses are from.
func SiteRanges() []netip.Prefix { return []netip.Prefix{siteRange4, siteRange6} }

func IsSite(a netip.Addr) bool { return siteRange4.Contains(a) || siteRange6.Contains(a) }

// Remember is off while no rule is by name: every site is forgotten.
func (s *Sites) Remember(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.on = on; !on {
		s.byName, s.byNumber = nil, nil
	}
}

// At is the site at an address of the node's own, and its real ones of the same family; none
// for one that isn't remembered.
func (s *Sites) At(a netip.Addr) (name string, real []netip.Addr) {
	b := a.AsSlice()
	number := binary.BigEndian.Uint32(b[len(b)-4:]) % siteNumbers
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.byNumber[number]
	if st == nil {
		return "", nil
	}
	st.used = time.Now()
	if a.Is4() {
		return st.name, st.real4
	}
	return st.name, st.real6
}

// Address is false while none is remembered. The real addresses are of one family.
func (s *Sites) Address(name string, real []netip.Addr) (netip.Addr, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.on {
		return netip.Addr{}, false
	}
	st := s.byName[name]
	if st == nil {
		st = s.add(name)
	}
	st.used = time.Now()
	if real[0].Is4() {
		st.real4 = real
		b := siteRange4.Addr().As4()
		binary.BigEndian.PutUint32(b[:], binary.BigEndian.Uint32(b[:])|st.number)
		return netip.AddrFrom4(b), true
	}
	st.real6 = real
	b := siteRange6.Addr().As16()
	binary.BigEndian.PutUint32(b[12:], st.number)
	return netip.AddrFrom16(b), true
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
	for s.last = max(s.last+1, time.Now().UnixNano()/int64(siteTick)); ; s.last++ {
		st.number = uint32(s.last % siteNumbers)
		if s.byNumber[st.number] == nil {
			break
		}
	}
	s.byName[name], s.byNumber[st.number] = st, st
	return st
}

// siteAnswer has the site's address in place of the real ones in m. What names addresses
// otherwise, HTTPS records with their hints, says that there is nothing.
//
// An answer with an address that the overlay's peers or the rules for local networks decide
// stays as it is: a rule for a name opens neither.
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
	var real []netip.Addr
	ttl := uint32(siteTTL)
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
		if IsSite(a) {
			return reply(req, dns.RcodeServerFailure)
		}
		if !a.IsGlobalUnicast() || a.Is4In6() || a.Is4() != (q.Qtype == dns.TypeA) || lists.Local().Contains(a) ||
			slices.ContainsFunc(cfg.Overlay, func(p netip.Prefix) bool { return p.Contains(a) }) {
			return m
		}
		real, ttl = append(real, a), min(ttl, rr.Header().Ttl)
	}
	if len(real) == 0 {
		return m
	}
	a, ok := s.opts.Sites.Address(name, real)
	if !ok { // the rules are just changing: a real address could go the wrong way
		return reply(req, dns.RcodeServerFailure)
	}
	out := reply(req, dns.RcodeSuccess)
	hdr := dns.RR_Header{Name: q.Name, Rrtype: q.Qtype, Class: dns.ClassINET, Ttl: ttl}
	if a.Is4() {
		out.Answer = []dns.RR{&dns.A{Hdr: hdr, A: a.AsSlice()}}
	} else {
		out.Answer = []dns.RR{&dns.AAAA{Hdr: hdr, AAAA: a.AsSlice()}}
	}
	return out
}
