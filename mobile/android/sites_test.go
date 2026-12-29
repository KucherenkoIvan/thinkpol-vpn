package android

import (
	"log/slog"
	"net/netip"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack/ipstacktest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packet"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// rules by name: a site that isn't in it is blocked.
type rules map[string]netmap.Action

func (r rules) way(name string, _ netip.Addr) netmap.Action {
	if a, ok := r[name]; ok {
		return a
	}
	return netmap.Block
}

// An app that keeps a site's address opens nothing by it in the next space, whose rules send
// that site direct too.
func TestASiteOfTheSpaceBefore(t *testing.T) {
	p, h := newPhone(t)
	to, seen := ipstacktest.Echo(t, "127.0.0.1:0", nil)
	run := func() (site netip.Addr) {
		dev := p.Device()
		reads(t, openTUN(t, p))
		rt := &routes{p: p, log: slog.New(slog.DiscardHandler)}
		if err := rt.Enforce(t.Context(), routetable.Want{Direct: &lists.Set{}, Sites: rules{"a.example": netmap.Direct, "b.example": netmap.Direct}.way}); err != nil {
			t.Fatal(err)
		}
		return dev.Stack.Sites.Address("a.example", to.Addr())
	}
	sends := func(site netip.Addr) {
		if _, err := h.tuns[len(h.tuns)-1].phone.Write(datagram("100.64.0.7:40000", netip.AddrPortFrom(site, to.Port()).String())); err != nil {
			t.Fatal(err)
		}
	}
	answered := func(site netip.Addr) {
		t.Helper()
		sends(site)
		if src, _, _ := packet.Addresses(h.tuns[len(h.tuns)-1].gets(t)); src != site {
			t.Errorf("an answer from %v, want %v", src, site)
		}
		<-seen
	}
	kept := run()
	answered(kept)
	next := run()
	sends(kept)
	answered(next)
	if len(seen) != 0 {
		t.Error("a datagram has left for a site of the space before")
	}
}

// No app outside the VPN gets out by a site's address either.
func TestASiteIsForTheVPNsApps(t *testing.T) {
	p, h := newPhone(t)
	d := openTUN(t, p)
	got := reads(t, d)
	var asked []netip.AddrPort
	h.asked, h.covered = func(_, to netip.AddrPort) { asked = append(asked, to) }, map[uint16]bool{40001: true}
	rt := &routes{p: p, log: slog.New(slog.DiscardHandler)}
	if err := rt.Enforce(t.Context(), routetable.Want{Direct: &lists.Set{}, Apps: []string{"org.example.a"}, Sites: rules{"a.example": netmap.Direct}.way}); err != nil {
		t.Fatal(err)
	}
	to, seen := ipstacktest.Echo(t, "127.0.0.1:0", nil)
	site := p.sites.Address("a.example", to.Addr())
	at := netip.AddrPortFrom(site, to.Port())
	for _, from := range []string{"100.64.0.7:40000", "100.64.0.7:40001"} {
		if _, err := h.tuns[0].phone.Write(datagram(from, at.String())); err != nil {
			t.Fatal(err)
		}
	}
	if src, dst, _ := packet.Addresses(h.tuns[0].gets(t)); src != site || dst != own4 {
		t.Errorf("an answer from %v to %v", src, dst)
	}
	if len(seen) != 1 || len(asked) != 2 || asked[0] != at {
		t.Errorf("%d datagrams have left; Android was asked for %v", len(seen), asked)
	}
	select {
	case <-got:
		t.Error("the engine got one")
	default:
	}
}

// The exit of its chain gets a packet for a site there, with the site's real address.
func TestASiteOfAChainIsCarried(t *testing.T) {
	p, h := newPhone(t)
	d := openTUN(t, p)
	reads(t, d)
	carried := make(chan []byte, 1)
	d.Carry(func(packet []byte, chain string) {
		if chain != "nl" {
			t.Errorf("it goes to the exit of %q", chain)
		}
		carried <- slices.Clone(packet)
	})
	rt := &routes{p: p, log: slog.New(slog.DiscardHandler)}
	if err := rt.Enforce(t.Context(), routetable.Want{Direct: &lists.Set{}, Sites: rules{"a.example": netmap.ToChain("nl")}.way}); err != nil {
		t.Fatal(err)
	}
	site := p.sites.Address("a.example", netip.MustParseAddr("192.0.2.1"))
	if _, err := h.tuns[0].phone.Write(datagram("100.64.0.7:40000", netip.AddrPortFrom(site, 443).String())); err != nil {
		t.Fatal(err)
	}
	if got := <-carried; !slices.Equal(got, datagram("100.64.0.7:40000", "192.0.2.1:443")) {
		t.Errorf("%x", got)
	}
}

// The addresses for sites are the VPN's, whatever goes direct, so the first rule by name
// needs no new VPN.
func TestTheVPNTakesTheSites(t *testing.T) {
	p, _ := newPhone(t)
	for _, direct := range [][]string{nil, {"0.0.0.0/0", "2000::/3"}, {"240.0.0.0/4", "2001::/16"}, {"240.1.0.0/16"}} {
		v := p.vpn(routetable.Want{Direct: set(t, direct...)})
		for _, r := range dns.SiteRanges() {
			for _, x := range v.Excluded {
				if x.Overlaps(r) {
					t.Errorf("%v direct: %v is outside", direct, x)
				}
			}
			if !v.Routes[len(v.Routes)-2].Overlaps(r) && !v.Routes[len(v.Routes)-1].Overlaps(r) {
				t.Errorf("%v isn't routed: %v", r, v.Routes)
			}
		}
		if len(direct) == 2 && len(v.Excluded) < 10 {
			t.Errorf("%v direct: only %v outside", direct, v.Excluded)
		}
	}
}

// The holder is who can have Android's apps ask for a name again.
func TestTheHolderIsToldOfChangedSites(t *testing.T) {
	p, h := newPhone(t)
	if p.Device().Stack.SitesChanged(); h.sitesChanged != 1 {
		t.Errorf("told %d times", h.sitesChanged)
	}
}
