package supervisor

import (
	"errors"
	"net/netip"
	"testing"
	"time"
)

func TestGrantsRefuse(t *testing.T) {
	own := []netip.Prefix{netip.MustParsePrefix("100.64.7.0/24"), netip.MustParsePrefix("192.168.1.0/24")}
	addrs := func(all ...string) (to []netip.AddrPort) {
		for _, a := range all {
			to = append(to, netip.MustParseAddrPort(a))
		}
		return to
	}
	const good = "100.64.9.9:40000"
	nine := addrs(good, good, good, good, good, good, good, good, good)
	for name, tc := range map[string]struct {
		from  uint16
		to    []netip.AddrPort
		taken bool
	}{
		"a provider's inner address": {40000, addrs(good), true},
		"a private one elsewhere":    {40000, addrs("192.168.2.4:5000", "10.0.0.1:1024"), true},
		"no source port":             {0, addrs(good), false},
		"nothing":                    {40000, nil, false},
		"more than a handful":        {40000, nine, false},
		"the space's network":        {40000, addrs("100.64.7.9:40000"), false},
		"the machine's":              {40000, addrs("192.168.1.1:5000"), false},
		"a well-known port":          {40000, addrs("192.0.2.1:53"), false},
		"IPv6":                       {40000, addrs("[2001:db8::1]:5000"), false},
		"IPv4 as IPv6":               {40000, addrs("[::ffff:192.0.2.1]:5000"), false},
		"loopback":                   {40000, addrs("127.0.0.1:5000"), false},
		"link-local":                 {40000, addrs("169.254.169.254:5000"), false},
		"a cloud's metadata":         {40000, addrs("100.100.100.200:5000"), false},
		"multicast":                  {40000, addrs("239.255.255.250:1900"), false},
		"broadcast":                  {40000, addrs("255.255.255.255:5000"), false},
	} {
		g := NewGrants(time.Time{})
		if err := g.Take(time.Time{}, 1, tc.from, tc.to, own); (err == nil) != tc.taken || len(g.open) > 0 != tc.taken {
			t.Errorf("%s: %v, holds %d", name, err, len(g.open))
		}
	}
	g := NewGrants(time.Time{})
	if err := g.Take(time.Time{}, 1, 40000, addrs("192.168.1.1:5000", good), own); err != nil || len(g.Dials()) != 1 || g.Dials()[0].Address != addrs(good)[0] {
		t.Errorf("a good one beside the machine's: %v, %v", g.Dials(), err)
	}
}

func TestGrantsAreFewAndSlow(t *testing.T) {
	to := []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:5000")}
	now, g := time.Time{}, NewGrants(time.Time{})
	for id := range uint64(maxGrants) {
		if err := g.Take(now, id, 40000, to, nil); err != nil {
			t.Fatal(id, err)
		}
	}
	now = now.Add(time.Hour)
	if err := g.Take(now, 100, 40000, to, nil); !errors.Is(err, errGrantLimit) {
		t.Fatalf("one held too many: %v", err)
	}
	// Giving them back at once opens no more than one each grantEvery.
	clear(g.open)
	taken := 0
	for id := range uint64(10 * grantBurst) {
		if g.Take(now, id, 40000, to, nil) == nil {
			taken++
		}
		clear(g.open)
	}
	if taken != grantBurst {
		t.Errorf("%d at once, want %d", taken, grantBurst)
	}
	if err := g.Take(now.Add(grantEvery), 1000, 40000, to, nil); err != nil {
		t.Errorf("after a while: %v", err)
	}
}
