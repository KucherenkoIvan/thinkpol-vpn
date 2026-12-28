package android

import (
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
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

func (a *app) rules(r rules, prefixes ...string) {
	a.d.sites.Remember(r != nil)
	w := ways{set: set(a.t, prefixes...)}
	if r != nil {
		w.site = r.way
	}
	a.d.change(w)
}

// site is the address that an app gets for a name.
func (a *app) site(t *testing.T, name string, real ...string) netip.Addr {
	t.Helper()
	var at []netip.Addr
	for _, r := range real {
		at = append(at, netip.MustParseAddr(r))
	}
	got, ok := a.d.sites.Address(name, at)
	if !ok {
		t.Fatalf("no address for %s", name)
	}
	return got
}

func TestTwoSitesAtOneAddress(t *testing.T) {
	a := newApp(t)
	a.rules(rules{"direct.example": netmap.Direct})
	for _, at := range []string{"127.0.0.1", "::1"} {
		to, got := farEnd(t, netip.AddrPortFrom(netip.MustParseAddr(at), 0).String())
		udp, _ := echo(t, to.String(), nil)
		one := netip.AddrPortFrom(a.site(t, "direct.example", at), to.Port())
		two := netip.AddrPortFrom(a.site(t, "other.example", at), to.Port())

		near, err := a.connect(t, one)
		if err != nil {
			t.Fatal(err)
		}
		far := <-got
		if _, err := far.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(near, make([]byte, 5)); err != nil {
			t.Errorf("%s: %v", at, err)
		}
		if _, err := a.connect(t, two); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%s: the other site: %v", at, err)
		}
		if len(got) != 0 {
			t.Errorf("%s: the other site has got a connection", at)
		}

		own := own4
		if to.Addr().Is6() {
			own = own6
		}
		c := a.port(t, netip.AddrPortFrom(own, 40000))
		if got := ask(t, c, one); string(got) != "who" { // from the address that it asked
			t.Errorf("%s: %q", at, got)
		}
		sockets := len(a.d.sockets)
		if !a.d.take(datagram(netip.AddrPortFrom(own, 40000).String(), two.String())) || len(a.d.sockets) != sockets || udp != to {
			t.Errorf("%s: a datagram for the other site has left", at)
		}
	}
	if len(a.engine) != 0 {
		t.Error("the engine got a packet for a site's address")
	}
}

// Two sites that one port of an app asks at one address have a socket each, so each answer is
// from the site that was asked.
func TestOnePortAsksTwoSites(t *testing.T) {
	a := newApp(t)
	a.rules(rules{"a.example": netmap.Direct, "b.example": netmap.Direct})
	to, seen := echo(t, "127.0.0.1:0", nil)
	c := a.port(t, netip.AddrPortFrom(own4, 40000))
	for _, name := range []string{"a.example", "b.example", "a.example"} {
		ask(t, c, netip.AddrPortFrom(a.site(t, name, "127.0.0.1"), to.Port()))
	}
	if x, y, z := <-seen, <-seen, <-seen; x == y || x != z {
		t.Errorf("sent from %v, %v and %v", x, y, z)
	}
}

func TestASitesOtherAddresses(t *testing.T) {
	a := newApp(t)
	way := func(_ string, at netip.Addr) netmap.Action {
		if at == netip.MustParseAddr("127.0.0.1") {
			return netmap.Direct
		}
		return netmap.ToChain("nl")
	}
	a.d.sites.Remember(true)
	a.d.change(ways{site: way})
	to, got := farEnd(t, "127.0.0.1:0")
	if _, err := a.connect(t, netip.AddrPortFrom(a.site(t, "a.example", "::1", "127.0.0.1"), to.Port())); err == nil {
		t.Error("opened, though its first address is the chain's")
	}
	a.rules(rules{"a.example": netmap.Direct})
	if _, err := a.connect(t, netip.AddrPortFrom(a.site(t, "a.example", "::1", "127.0.0.1"), to.Port())); err != nil {
		t.Errorf("nobody listens at the first address: %v", err)
	} else {
		<-got
	}
}

// An app may keep a site's address for longer than it should.
func TestAKeptAddressAfterTheRulesChange(t *testing.T) {
	a := newApp(t)
	a.rules(rules{"a.example": netmap.Direct})
	to, got := farEnd(t, "127.0.0.1:0")
	udp, _ := echo(t, "127.0.0.1:0", nil)
	kept := a.site(t, "a.example", "127.0.0.1")
	near, err := a.connect(t, netip.AddrPortFrom(kept, to.Port()))
	if err != nil {
		t.Fatal(err)
	}
	far := <-got
	ask(t, a.port(t, netip.AddrPortFrom(own4, 40000)), netip.AddrPortFrom(kept, udp.Port()))
	refused := func(when string) {
		t.Helper()
		if _, err := a.connect(t, netip.AddrPortFrom(kept, to.Port())); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%s: %v", when, err)
		}
		if !a.d.take(datagram("100.64.0.7:40000", netip.AddrPortFrom(kept, udp.Port()).String())) || len(a.d.sockets) != 0 {
			t.Errorf("%s: a datagram has left", when)
		}
	}
	// Its address on the list of direct ones changes nothing.
	a.rules(rules{"a.example": netmap.ToChain("nl")}, "0.0.0.0/0")
	if _, err := far.Read(make([]byte, 1)); !errors.Is(err, unix.ECONNRESET) {
		t.Errorf("the far end hears %v", err)
	}
	if _, err := near.Read(make([]byte, 1)); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("the app hears %v", err)
	}
	refused("into the tunnel")
	a.rules(nil, "0.0.0.0/0")
	refused("no rule by name")
	a.rules(rules{"a.example": netmap.Direct})
	refused("a rule again, before the app has asked again")
	if a.site(t, "a.example", "127.0.0.1") == kept {
		t.Error("a forgotten site has its last address")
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
	to, seen := echo(t, "127.0.0.1:0", nil)
	site, _ := p.sites.Address("a.example", []netip.Addr{to.Addr()})
	at := netip.AddrPortFrom(site, to.Port())
	for _, from := range []string{"100.64.0.7:40000", "100.64.0.7:40001"} {
		if _, err := h.tuns[0].phone.Write(datagram(from, at.String())); err != nil {
			t.Fatal(err)
		}
	}
	if src, dst, _ := addresses(h.tuns[0].gets(t)); src != site || dst != own4 {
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
	if err := rt.Enforce(t.Context(), routetable.Want{Direct: &lists.Set{}, Apps: []string{"org.example.a"}}); err != nil {
		t.Fatal(err)
	}
	if name, _ := p.sites.At(site); name != "" {
		t.Error("no rule is by name, and a name is remembered")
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
