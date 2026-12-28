package dns

import (
	"fmt"
	"net/netip"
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
		ttl    uint32
	}{
		"IPv4":                        {dns.TypeA, 0, []string{"a. 300 IN A 192.0.2.1", "a. 7 IN A 192.0.2.2"}, true, answer{0, []string{"site"}}, 7},
		"IPv6":                        {dns.TypeAAAA, 0, []string{"a. 300 IN AAAA 2001:db8::1"}, true, answer{0, []string{"site"}}, siteTTL},
		"an alias":                    {dns.TypeA, 0, []string{"a. 300 IN CNAME b.", "b. 300 IN A 192.0.2.1"}, true, answer{0, []string{"site"}}, siteTTL},
		"no rule by name":             {dns.TypeA, 0, []string{"a. 300 IN A 192.0.2.1"}, false, answer{0, []string{"192.0.2.1"}}, 300},
		"hints of real addresses":     {dns.TypeHTTPS, 0, []string{"a. 300 IN HTTPS 1 . alpn=h3 ipv4hint=192.0.2.1"}, true, answer{}, 0},
		"everything":                  {dns.TypeANY, 0, []string{"a. 300 IN A 192.0.2.1"}, true, answer{}, 0},
		"no such name":                {dns.TypeA, dns.RcodeNameError, nil, true, answer{dns.RcodeNameError, nil}, 0},
		"no address":                  {dns.TypeAAAA, 0, nil, true, answer{}, 0},
		"one of the local network":    {dns.TypeA, 0, []string{"a. 300 IN A 192.0.2.1", "a. 300 IN A 192.168.1.9"}, true, answer{0, []string{"192.0.2.1", "192.168.1.9"}}, 300},
		"one of the overlay":          {dns.TypeA, 0, []string{"a. 300 IN A 100.64.0.9"}, true, answer{0, []string{"100.64.0.9"}}, 300},
		"the phone itself":            {dns.TypeA, 0, []string{"a. 300 IN A 127.0.0.1"}, true, answer{0, []string{"127.0.0.1"}}, 300},
		"one of the node's for sites": {dns.TypeA, 0, []string{"a. 300 IN A 240.0.0.1"}, true, answer{dns.RcodeServerFailure, nil}, 0},
	} {
		sites := &Sites{}
		sites.Remember(true)
		s := New(Options{Upstreams: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53")}, Sites: sites})
		s.exchange = func(q *dns.Msg, _ netip.AddrPort, _ dialFunc, _ time.Duration) (*dns.Msg, error) {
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
				if rr.Header().Ttl > tc.ttl || rr.Header().Name != "a." {
					t.Errorf("%s: %v", name, rr)
				}
				text := a.String()
				if IsSite(a) {
					text = "site"
					if of, real := sites.At(a); of != "a" || len(real) == 0 || real[0].Is4() != a.Is4() {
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
		real := []netip.Addr{netip.MustParseAddr("192.0.2.1")}
		given := map[netip.Addr]string{}
		give := func(s *Sites, name string) netip.Addr {
			t.Helper()
			a, ok := s.Address(name, real)
			if other, taken := given[a]; !ok || !IsSite(a) || taken && other != name {
				t.Fatalf("%s has %v, which was %q's", name, a, other)
			}
			given[a] = name
			return a
		}
		for run := range 3 { // a node that starts again
			s := &Sites{}
			if _, ok := s.Address("a.example", real); ok {
				t.Error("remembered without a rule by name")
			}
			s.Remember(true)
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
			if name, got := s.At(second); name != "" || got != nil {
				t.Errorf("the longest unused is still %q", name)
			}
			if len(s.byName) != maxSites || len(s.byNumber) != maxSites {
				t.Errorf("%d names and %d numbers", len(s.byName), len(s.byNumber))
			}
			if give(s, fmt.Sprint(run, ".first")) != first {
				t.Error("a site's address has changed")
			}
			s.Remember(false)
			if name, _ := s.At(first); name != "" || len(s.byName) != 0 {
				t.Error("remembered with no rule by name left")
			}
			bubble.Pass(time.Second)
		}
	})
}
