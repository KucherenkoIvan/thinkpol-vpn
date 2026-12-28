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

// worthANewVPN is how many more ranges outside are: those spare the battery, and what the
// member sends direct by hand isn't many.
const worthANewVPN = 50

// routes is a VPN's. The node is outside of it, so what else a [routetable.Want] keeps out
// needs nothing.
type routes struct {
	p   *Phone
	log *slog.Logger

	mu sync.Mutex
	// asked is what Enforce was last given, and made the VPN there is: they differ while the
	// VPN goes on with fewer or more ranges outside than it would get now.
	asked, made VPN
	status      dataplane.RouteTableStatus
}

func (r *routes) Enforce(_ context.Context, w routetable.Want) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.p.setDirect(w.Direct)
	if w.Interim {
		return nil
	}
	v := r.p.vpn(w)
	if reflect.DeepEqual(v, r.asked) {
		return nil
	}
	if r.status.Enforced && r.goesOn(v, w) {
		r.asked = v
		return nil
	}
	tun, err := r.p.holder.SetUp(v)
	if err != nil {
		r.asked, r.status = VPN{}, dataplane.RouteTableStatus{Error: dataplane.RouteTableApplyFailed}
		return fmt.Errorf("android's VPN: %w", err)
	}
	if tun != nil {
		if err := r.p.swap(tun, w); err != nil {
			r.asked, r.status = VPN{}, dataplane.RouteTableStatus{Error: dataplane.RouteTableApplyFailed}
			return err
		}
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

// goesOn is whether the VPN there is does for v: [direct] opens what Android could have left
// outside.
func (r *routes) goesOn(v VPN, w routetable.Want) bool {
	but := r.made
	but.Excluded = v.Excluded
	if !reflect.DeepEqual(but, v) || len(v.Excluded) > len(r.made.Excluded)+worthANewVPN {
		return false
	}
	var b lists.Builder
	for _, p := range r.made.Excluded {
		_ = b.AddPrefix(p) // it came from a set
	}
	outside, _ := b.Build()
	if outside.Minus(w.Direct).IsEmpty() {
		return true
	}
	if w.ListArrived {
		r.log.Info("a list has fewer ranges than before: those that Android has left outside the VPN go direct until the next connect")
	}
	return w.ListArrived
}

func (p *Phone) setDirect(set *lists.Set) {
	if d := p.vpnNow(); d != nil {
		d.direct.change(set)
	}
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
	made := &vpnTUN{device: d}
	if len(w.Apps) > 0 {
		made.flows = &flows{covers: p.holder.Covers}
	}
	var err error
	if made.direct, err = newDirect(w.Direct, func(packet []byte) { _, _ = d.Write([][]byte{packet}, 0) }); err != nil {
		_ = d.Close()
		return err
	}
	p.mu.Lock()
	t := p.tun
	p.mu.Unlock()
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
