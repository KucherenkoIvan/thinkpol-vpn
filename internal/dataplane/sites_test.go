package dataplane_test

import (
	"context"
	"net/netip"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

type siteTUN struct {
	tun.Device
	way func() (chain string, ok bool)
	by  atomic.Pointer[func(packet []byte, chain string)]
}

func (t *siteTUN) Carry(by func(packet []byte, chain string)) { t.by.Store(&by) }

func (t *siteTUN) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	n, err := t.Device.Read(bufs, sizes, offset)
	if t.way == nil {
		return n, err
	}
	if chain, ok := t.way(); ok {
		for i := range n {
			(*t.by.Load())(bufs[i][offset:offset+sizes[i]], chain)
		}
		return 0, err
	}
	return n, err
}

// A route table hears where each site goes, by the first rule that decides its name
// or its address, and of a change before the router: a site that goes direct no more ends
// there first. One whose TUN doesn't keep sites apart isn't told.
func TestTheRouteTableHearsWhereSitesGo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, b := m0()
		at, blocked := netip.MustParseAddr("198.51.100.7"), netip.MustParseAddr("192.0.2.7")
		named := []string{"cidr:192.0.2.0/24 -> block", "domain-suffix:a.example -> direct", "default -> chain:exit2"}
		withChain(t, a, s, named...)
		rt, other := &fakeRouteTable{}, &fakeRouteTable{}
		a.routes, b.routes, a.sites = rt, other, true
		b.section.Rules, b.section.Chains = a.section.Rules, a.section.Chains
		for _, nd := range []*node{s, a, b} {
			nd.start(t, net)
		}
		if calls, _ := other.since(0); calls[0].Sites != nil {
			t.Error("it was told of sites")
		}
		calls, n := rt.since(0)
		way := calls[0].Sites
		for _, x := range []struct {
			name string
			at   netip.Addr
			want netmap.ActionKind
		}{{"www.a.example", at, netmap.ActionDirect}, {"www.a.example", blocked, netmap.ActionBlock}, {"b.example", at, netmap.ActionChain}} {
			if got := way(x.name, x.at).Kind; got != x.want {
				t.Errorf("%s at %v: %v, want %v", x.name, x.at, got, x.want)
			}
		}
		if calls[0].Direct.Contains(at) {
			t.Error("the site's address goes direct whatever its name")
		}

		withChain(t, a, s, "domain-suffix:b.example -> direct", "default -> chain:exit2")
		if err := a.engine.Apply(context.Background(), a.section); err != nil {
			t.Fatal(err)
		}
		calls, n2 := rt.since(n)
		if len(calls) != 2 || !calls[0].Interim {
			t.Fatalf("%d Enforce calls for a site less, want the shrink and the new set", len(calls))
		}
		if got := calls[0].Sites("a.example", at).Kind; got != netmap.ActionChain {
			t.Errorf("before the router changes, a.example goes %v", got)
		}

		withChain(t, a, s, "default -> chain:exit2")
		if err := a.engine.Apply(context.Background(), a.section); err != nil {
			t.Fatal(err)
		}
		calls, _ = rt.since(n2)
		for i, w := range calls {
			if got := w.Sites("b.example", at).Kind; got != netmap.ActionChain {
				t.Errorf("Enforce %d of %d: no rule is by name, and b.example goes %v", i+1, len(calls), got)
			}
		}
	})
}

// A site goes through its own chain, though the default rule sends nothing there, and is
// blocked where that can't carry it, whatever its real address does.
func TestASiteGoesItsOwnWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, _ := m0()
		withChain(t, a, s, "domain-suffix:a.example -> chain:exit2", "default -> direct")
		var way atomic.Pointer[string]
		a.sites, a.way = true, func() (string, bool) {
			if w := way.Load(); w != nil {
				return *w, true
			}
			return "", false
		}
		s.start(t, net)
		a.start(t, net)
		at := netip.MustParseAddr("198.51.100.7")
		for want, w := range map[string]*string{sentDirect: nil, exitOf(s): new("exit2"), sentBlocked: new("exit1")} {
			way.Store(w)
			if got := routeOf(t, a, at); got != want {
				t.Errorf("%s, want %s", got, want)
			}
		}
		if skipped := a.engine.Status().Rules.Skipped; len(skipped) != 0 {
			t.Errorf("not enforced as written: %v", skipped)
		}
	})
}
