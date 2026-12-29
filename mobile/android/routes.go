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
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/sites"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

// maxExcluded is how many ranges may stay outside the VPN. An app that watches the network
// gets all of them, and Android drops what doesn't fit in the app's 500 KB: at 1000 it just
// did.
const maxExcluded = 500

// worthANewVPN is how many more ranges outside are: those spare the battery, and what the
// member sends direct by hand isn't many.
const worthANewVPN = 50

// routes is a VPN's. The node is outside of it, so what else a [routetable.Want] keeps out
// needs nothing.
type routes struct {
	p   *Phone
	log *slog.Logger

	mu sync.Mutex
	// made is the VPN there is. It goes on with fewer or more ranges outside than it would
	// get now.
	made VPN
	// outside is what Android has left outside, less what a list has lost since.
	outside *lists.Set
	status  dataplane.RouteTableStatus
}

func (r *routes) Enforce(_ context.Context, w routetable.Want) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.p.setWays(sites.Ways{Direct: w.Direct, Site: w.Sites})
	if w.Interim {
		return nil
	}
	v := r.p.vpn(w)
	if r.status.Enforced && r.goesOn(v, w) {
		return nil
	}
	tun, err := r.p.holder.SetUp(v)
	if err != nil {
		r.status = dataplane.RouteTableStatus{Error: dataplane.RouteTableApplyFailed}
		return fmt.Errorf("android's VPN: %w", err)
	}
	if tun != nil {
		if err := r.p.swap(tun, w); err != nil {
			r.status = dataplane.RouteTableStatus{Error: dataplane.RouteTableApplyFailed}
			return err
		}
	}
	var b lists.Builder
	for _, p := range v.Excluded {
		_ = b.AddPrefix(p) // it came from a set
	}
	r.made, r.status = v, dataplane.RouteTableStatus{Enforced: true, Routes: len(v.Routes) + len(v.Excluded)}
	r.outside, _ = b.Build()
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

// goesOn is whether the VPN there is does for v: [direct] opens what Android could have left
// outside.
func (r *routes) goesOn(v VPN, w routetable.Want) bool {
	but := r.made
	but.Excluded = v.Excluded
	if !reflect.DeepEqual(but, v) || len(v.Excluded) > len(r.made.Excluded)+worthANewVPN {
		return false
	}
	if r.outside.Minus(w.Direct).IsEmpty() {
		return true
	}
	if w.ListArrived {
		r.outside = r.outside.Intersect(w.Direct)
		r.log.Info("a list has fewer ranges than before: those that Android has left outside the VPN go direct until the next connect")
	}
	return w.ListArrived
}

func (p *Phone) setWays(w sites.Ways) {
	p.mu.Lock()
	t := p.tun
	p.mu.Unlock()
	if t == nil {
		return
	}
	if d := t.now.Load(); d != nil {
		d.direct.Change(w)
	}
	t.sites.Change(w)
}

func (p *Phone) vpnNow() *vpnTUN {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tun == nil {
		return nil
	}
	return p.tun.now.Load()
}

func (p *Phone) swap(d device, w routetable.Want) error {
	p.mu.Lock()
	t := p.tun
	p.mu.Unlock()
	direct, err := newDirect(sites.Ways{Direct: w.Direct, Site: w.Sites}, p.sites, func(packet []byte) { _ = t.toPhone([][]byte{packet}, 0) })
	if err != nil {
		_ = d.Close()
		return err
	}
	made := &vpnTUN{device: d, direct: direct}
	if len(w.Apps) > 0 {
		made.flows = &flows{covers: p.holder.Covers}
	}
	t.swap(made)
	return nil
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
	// Always, so that the first rule by name needs no new VPN.
	v.Excluded = largest(w.Direct.Minus(siteRanges()), maxExcluded)
	return v
}

var siteRanges = sync.OnceValue(func() *lists.Set {
	var b lists.Builder
	for _, p := range dns.SiteRanges() {
		_ = b.AddPrefix(p)
	}
	s, _ := b.Build()
	return s
})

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
