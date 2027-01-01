package dns

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miekg/dns"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
)

func TestWhatASiteIsAnswered(t *testing.T) {
	type answer struct {
		rcode   int
		records []string // of the type that is asked for; "site" is an address of the node's own
	}
	for name, tc := range map[string]struct {
		qtype  uint16
		rcode  int
		has    []string
		byName bool
		want   answer
	}{
		"IPv4":                        {dns.TypeA, 0, []string{"a. 300 IN A 192.0.2.1", "a. 7 IN A 192.0.2.2"}, true, answer{0, []string{"site"}}},
		"IPv6":                        {dns.TypeAAAA, 0, []string{"a. 300 IN AAAA 2001:db8::1"}, true, answer{0, []string{"site"}}},
		"an alias":                    {dns.TypeA, 0, []string{"a. 300 IN CNAME b.", "b. 300 IN A 192.0.2.1"}, true, answer{0, []string{"site"}}},
		"no rule by name":             {dns.TypeA, 0, []string{"a. 300 IN A 192.0.2.1"}, false, answer{0, []string{"192.0.2.1"}}},
		"hints of real addresses":     {dns.TypeHTTPS, 0, []string{"a. 300 IN HTTPS 1 . alpn=h3 ipv4hint=192.0.2.1"}, true, answer{}},
		"everything":                  {dns.TypeANY, 0, []string{"a. 300 IN A 192.0.2.1"}, true, answer{}},
		"no such name":                {dns.TypeA, dns.RcodeNameError, nil, true, answer{dns.RcodeNameError, nil}},
		"no address":                  {dns.TypeAAAA, 0, nil, true, answer{}},
		"one of the local network":    {dns.TypeA, 0, []string{"a. 300 IN A 192.168.1.9", "a. 300 IN A 192.168.1.8"}, true, answer{0, []string{"192.168.1.9", "192.168.1.8"}}},
		"a public one among others":   {dns.TypeA, 0, []string{"a. 300 IN A 192.168.1.9", "a. 300 IN A 192.0.2.1", "a. 300 IN A 100.64.0.9"}, true, answer{0, []string{"site"}}},
		"IPv4 as IPv6":                {dns.TypeAAAA, 0, []string{"a. 300 IN AAAA ::ffff:192.0.2.1"}, true, answer{dns.RcodeServerFailure, nil}},
		"one of the overlay":          {dns.TypeA, 0, []string{"a. 300 IN A 100.64.0.9"}, true, answer{0, []string{"100.64.0.9"}}},
		"the phone itself":            {dns.TypeA, 0, []string{"a. 300 IN A 127.0.0.1"}, true, answer{0, []string{"127.0.0.1"}}},
		"one of the node's for sites": {dns.TypeA, 0, []string{"a. 300 IN A 240.0.0.1"}, true, answer{dns.RcodeServerFailure, nil}},
	} {
		sites := &Sites{}
		s := New(Options{Upstreams: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53")}, Sites: sites})
		s.exchange = func(_ context.Context, q *dns.Msg, _ netip.AddrPort, _ dialFunc, _ time.Duration) (*dns.Msg, error) {
			m := reply(q, tc.rcode)
			for _, text := range tc.has {
				rr, err := dns.NewRR(text)
				if err != nil {
					t.Fatal(err)
				}
				m.Answer = append(m.Answer, rr)
			}
			return m, nil
		}
		cfg := &Config{Clients: []netip.Prefix{netip.PrefixFrom(laptop4, 32)}, Overlay: overlayNet,
			Route: func(string) Route { return Route{Kind: RouteDirect, ByName: tc.byName} }}
		for range 2 { // the second one is cached
			m := s.answer(cfg, laptop4, new(dns.Msg).SetQuestion("a.", tc.qtype))
			got := answer{rcode: m.Rcode}
			for _, rr := range m.Answer {
				var a netip.Addr
				switch rr := rr.(type) {
				case *dns.A:
					a, _ = netip.AddrFromSlice(rr.A.To4())
				case *dns.AAAA:
					a, _ = netip.AddrFromSlice(rr.AAAA)
				default:
					t.Errorf("%s: %v", name, rr)
				}
				if rr.Header().Ttl != 0 || rr.Header().Name != "a." {
					t.Errorf("%s: %v", name, rr)
				}
				text := a.String()
				if IsSite(a) {
					text = "site"
					if of, real := sites.At(a); of != "a" || !real.IsGlobalUnicast() || real.IsPrivate() || real.Is4() != a.Is4() {
						t.Errorf("%s: %v is %q at %v", name, a, of, real)
					}
				}
				got.records = append(got.records, text)
			}
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("%s: %v, want %v", name, got, tc.want)
			}
		}
	}
}

func TestAnAddressStandsForOneSite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		real := netip.MustParseAddr("192.0.2.1")
		given := map[netip.Addr]string{}
		give := func(s *Sites, name string) netip.Addr {
			t.Helper()
			a := s.Address(name, real)
			if other, taken := given[a]; !IsSite(a) || taken && other != name {
				t.Fatalf("%s has %v, which was %q's", name, a, other)
			}
			given[a] = name
			return a
		}
		for run := range 3 { // a node that starts again
			s := &Sites{}
			first, second := give(s, fmt.Sprint(run, ".first")), give(s, fmt.Sprint(run, ".second"))
			bubble.Pass(time.Second)
			for i := range maxSites - 1 { // 40 names within the clock's step, as a page has them
				give(s, fmt.Sprint(run, ".", i))
				if i%40 == 0 {
					bubble.Pass(time.Second)
					s.At(first)
				}
			}
			if name, _ := s.At(first); name != fmt.Sprint(run, ".first") {
				t.Errorf("one in use is %q's now", name)
			}
			if name, got := s.At(second); name != "" || got.IsValid() {
				t.Errorf("the longest unused is still %q", name)
			}
			if len(s.byName) != maxSites || len(s.byNumber) != maxSites {
				t.Errorf("%d names and %d numbers", len(s.byName), len(s.byNumber))
			}
			if give(s, fmt.Sprint(run, ".first")) != first {
				t.Error("a site's address has changed")
			}
			bubble.Pass(time.Second)
		}
	})
}

// An address whose site is forgotten is kept back until every other one has been given, and one in
// use for good, whatever the clock does.
func TestAnAddressIsKeptBack(t *testing.T) {
	range4, numbers := siteRange4, siteNumbers
	defer func() { siteRange4, siteNumbers = range4, numbers }()
	siteRange4, siteNumbers = netip.MustParsePrefix("198.18.0.0/18"), 1<<13
	synctest.Test(t, func(t *testing.T) {
		s, real := &Sites{}, netip.MustParseAddr("192.0.2.1")
		inUse, first := s.Address("in use", real), s.Address("first", real)
		given := map[netip.Addr]bool{inUse: true, first: true}
		for i := 0; ; i++ {
			bubble.Pass(time.Hour)
			a := s.Address(fmt.Sprint(i), real)
			if name, _ := s.At(inUse); name != "in use" {
				t.Fatalf("the one in use is %q's", name)
			}
			if a == first {
				break
			}
			if given[a] {
				t.Fatalf("%v again after %d", a, len(given))
			}
			given[a] = true
		}
		if want := int(siteNumbers) - 3; len(given) != want {
			t.Errorf("given again after %d, want %d", len(given), want)
		}
	})
}

// Windows has no way to an address in 240.0.0.0/4.
func TestTheRangeOnWindows(t *testing.T) {
	windows := siteRangeOf("windows")
	if windows.Overlaps(netip.MustParsePrefix("240.0.0.0/4")) || windows.Overlaps(siteRangeOf("darwin")) || siteRangeOf("darwin") != siteRangeOf("linux") {
		t.Errorf("%v on Windows, %v on a Mac", windows, siteRangeOf("darwin"))
	}
}

// Both of a site's addresses stand for it, and no site has one that is a TUN's or a network's.
func TestADirectSitesOtherAddress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, real, direct := &Sites{}, netip.MustParseAddr("192.0.2.1"), DirectSites()
		first := direct.Masked().Addr()
		reserved := []netip.Addr{first, first.Next()}
		s.last = time.Now().UnixNano()/int64(siteTick)/int64(siteNumbers)*int64(siteNumbers) + int64(siteNumbers) - 3 // the numbers are about to begin again
		for i := range 6 {
			name := fmt.Sprint(i)
			a := s.Address(name, real)
			b := DirectSite(a)
			if direct.Contains(a) || !direct.Contains(b) || !IsSite(b) || DirectSite(b) != b || slices.Contains(reserved, b) || !direct.Contains(b.Next()) {
				t.Errorf("%v and %v", a, b)
			}
			for _, at := range []netip.Addr{a, b} {
				if got, to := s.At(at); got != name || to != real {
					t.Errorf("%v is %q's at %v", at, got, to)
				}
			}
		}
	})
}

// client is laptop4's.
type client struct {
	dns.ResponseWriter
	got *dns.Msg
}

func (c *client) RemoteAddr() net.Addr { return &net.UDPAddr{IP: laptop4.AsSlice()} }
func (c *client) LocalAddr() net.Addr  { return &net.UDPAddr{} }
func (c *client) WriteMsg(m *dns.Msg) error {
	c.got = m
	return nil
}

// A lookup that is under way as a rule by name comes gives no real address away.
func TestARuleThatComesDuringALookup(t *testing.T) {
	config := func(byName bool) *Config {
		return &Config{Clients: []netip.Prefix{netip.PrefixFrom(laptop4, 32)}, Route: func(string) Route { return Route{Kind: RouteDirect, ByName: byName} }}
	}
	s := New(Options{Upstreams: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53")}, Sites: &Sites{}})
	s.cfg.Store(config(false))
	s.exchange = func(_ context.Context, q *dns.Msg, _ netip.AddrPort, _ dialFunc, _ time.Duration) (*dns.Msg, error) {
		s.cfg.Store(config(true))
		m := reply(q, dns.RcodeSuccess)
		rr, err := dns.NewRR("a. 300 IN A 192.0.2.1")
		m.Answer = []dns.RR{rr}
		return m, err
	}
	w := &client{}
	s.serveDNS(w, new(dns.Msg).SetQuestion("a.", dns.TypeA))
	if w.got == nil || len(w.got.Answer) != 1 {
		t.Fatalf("answered %v", w.got)
	}
	if a, _ := netip.AddrFromSlice(w.got.Answer[0].(*dns.A).A.To4()); !IsSite(a) {
		t.Errorf("a real address: %v", a)
	}
}
