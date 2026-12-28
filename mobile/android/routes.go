package android

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"reflect"
	"slices"
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

// maxExcluded is how many ranges may stay outside the VPN. An app that watches the network
// gets all of them, and Android drops what doesn't fit in the app's 500 KB: at 1000 it just
// did.
const maxExcluded = 500

// routes is a VPN's. The node is outside of it, so what else a [routetable.Want] keeps out
// needs nothing.
type routes struct {
	p   *Phone
	log *slog.Logger

	mu sync.Mutex
	// asked is what Enforce was last given, and made the VPN there is: they differ while a
	// list that came waits for the next start.
	asked, made VPN
	status      dataplane.RouteTableStatus
}

func (r *routes) Enforce(_ context.Context, w routetable.Want) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	v := r.p.vpn(w)
	if reflect.DeepEqual(v, r.asked) {
		return nil
	}
	if w.ListArrived && r.status.Enforced && slices.ContainsFunc(r.made.Excluded, func(p netip.Prefix) bool { return !lists.Local().Contains(p.Addr()) }) {
		r.asked = v
		r.log.Info("a list changed what goes direct: what is new of it goes through the exit node until the next connect")
		return nil
	}
	tun, err := r.p.holder.SetUp(v)
	if err != nil {
		r.asked, r.status = VPN{}, dataplane.RouteTableStatus{Error: dataplane.RouteTableApplyFailed}
		return fmt.Errorf("android's VPN: %w", err)
	}
	if tun != nil {
		r.p.swap(tun, v.Apps)
	}
	r.asked, r.made, r.status = v, v, dataplane.RouteTableStatus{Enforced: true, Routes: len(v.Routes) + len(v.Excluded)}
	r.log.Info("the VPN is set up", "routes", len(v.Routes), "excluded", len(v.Excluded))
	return nil
}

func (r *routes) Status() dataplane.RouteTableStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

func (*routes) Changed() <-chan struct{} { return nil }

func (r *routes) Close() error { return r.p.holder.TakeDown() }

func (p *Phone) swap(d device, apps []string) {
	p.mu.Lock()
	t := p.tun
	p.mu.Unlock()
	var f *flows
	if len(apps) > 0 {
		f = &flows{covers: p.holder.Covers}
	}
	t.swap(d, f)
}

// vpn takes IPv6 in whether the overlay carries it or not: outside it would leave in the
// clear.
func (p *Phone) vpn(w routetable.Want) VPN {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := VPN{Addresses: p.addresses, Resolver: Resolver, MTU: MTU, Apps: w.Apps, Routes: []netip.Prefix{netip.PrefixFrom(Resolver, 32)}}
	if len(p.search) > 0 {
		v.Search = p.search[:1]
	}
	if w.Mode == routetable.ModeLAN {
		for _, a := range w.Nodes {
			v.Routes = append(v.Routes, netip.PrefixFrom(a, a.BitLen()))
		}
		return v
	}
	v.Routes = append(append(v.Routes, w.Overlay...), netip.PrefixFrom(netip.IPv4Unspecified(), 0), netip.PrefixFrom(netip.IPv6Unspecified(), 0))
	v.Excluded = largest(w.Direct, maxExcluded)
	return v
}

// largest are n of direct's ranges: the local networks', then the largest, IPv4's before
// IPv6's.
func largest(direct *lists.Set, n int) []netip.Prefix {
	all := direct.Prefixes()
	order := func(p netip.Prefix) int {
		switch {
		case lists.Local().Contains(p.Addr()):
			return 0
		case p.Addr().Is4():
			return 1 + p.Bits()
		}
		return 100 + p.Bits()
	}
	slices.SortStableFunc(all, func(a, b netip.Prefix) int { return cmp.Compare(order(a), order(b)) })
	return all[:min(len(all), n)]
}
