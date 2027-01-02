package dataplane_test

import (
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// say has a program of from's send a datagram to everybody at to.
func say(from *node, src netip.Addr, to string) {
	from.stack.send(packettest.UDPDatagram(netip.AddrPortFrom(src, 4000), netip.MustParseAddrPort(to), []byte("anyone?")))
}

// heard is who sent the datagrams that the node's programs got since the last call, and where to.
func heard(n *node) (out []string) {
	bubble.Pass(time.Second)
	for {
		select {
		case p := <-n.stack.got:
			if s, d, _, ok := packettest.UDPData(p); ok {
				out = append(out, s.Addr().String()+" to "+d.Addr().String())
			}
		default:
			return out
		}
	}
}

func setHears(from, to *node, hears bool) {
	i := slices.IndexFunc(from.section.Peers, func(p netmap.Peer) bool { return p.ID == to.id })
	from.section.Peers = slices.Clone(from.section.Peers)
	from.section.Peers[i].Hears = hears
}

// atHome is a local network that broadcasts are repeated to.
type atHome struct {
	got      int
	networks []netip.Prefix // the last one's
}

func (h *atHome) Repeat(_ []byte, networks []netip.Prefix) { h.got, h.networks = h.got+1, networks }
func (h *atHome) Close() error                             { return nil }

// Two devices whose map says so hear each other through a relay, which gets nothing, by each
// address that reaches everybody; a map that says otherwise ends it while they run.
func TestDevicesHearEachOthersBroadcasts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, s, b := m0()
		a.ifc, a.routes = &fakeInterface{}, &fakeRouteTable{}
		a.repeater, b.repeater = &atHome{}, &atHome{}
		setHears(a, b, true)
		setHears(b, a, true)
		net := memory.NewNetwork(memory.Datagram)
		for _, nd := range []*node{s, a, b} {
			nd.start(t, net)
		}
		ping(t, a, b.v4)
		hear := func(want bool) {
			t.Helper()
			const last = "100.64.255.255" // space4's
			for _, c := range []struct {
				from, to *node
				src      netip.Addr
				dst      string
			}{
				{a, b, a.v4, "255.255.255.255"}, {a, b, a.v4, last}, {a, b, a.v4, "239.1.2.3"}, {a, b, a.v6, "ff05::1234"},
				{b, a, b.v4, "255.255.255.255"}, {b, a, b.v4, last}, {b, a, b.v4, "239.1.2.3"}, {b, a, b.v6, "ff02::1234"},
			} {
				say(c.from, c.src, netip.AddrPortFrom(netip.MustParseAddr(c.dst), 27015).String())
				var all []string
				if want {
					all = []string{c.src.String() + " to " + c.dst}
				}
				if got := heard(c.to); !slices.Equal(got, all) {
					t.Errorf("%s to %s: %s hears %q, want %q", c.from.name, c.dst, c.to.name, got, all)
				}
				if got := heard(s); len(got) != 0 {
					t.Errorf("%s to %s: the relay's programs got %q", c.from.name, c.dst, got)
				}
			}
			if c := a.ifc.calls(); c[len(c)-1].Broadcasts != want {
				t.Errorf("the TUN's configuration says broadcasts %v, want %v", c[len(c)-1].Broadcasts, want)
			}
		}
		hear(true)
		setHears(a, b, false)
		setHears(b, a, false)
		a.apply(t)
		b.apply(t)
		hear(false)
		setHears(a, b, true)
		a.apply(t)
		bubble.Pass(time.Second)
		say(a, a.v4, "255.255.255.255:27015")
		say(b, b.v4, "255.255.255.255:27015")
		if got := append(heard(a), heard(b)...); len(got) != 0 {
			t.Errorf("with the map of one alone saying so, programs got %q", got)
		}
	})
}

// A broadcast is repeated at home while the local network is outside the tunnel, and for a node
// with hearers alone.
func TestBroadcastsAreRepeatedAtHome(t *testing.T) {
	home := rules.Local{LocalNetwork: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}}
	for name, c := range map[string]struct {
		lan, hears bool
		rules      rules.Local
		want       int
	}{
		"in the tunnel":                    {hears: true},
		"with the local network allowed":   {hears: true, rules: home, want: 1},
		"in mode lan":                      {hears: true, lan: true, want: 1},
		"in mode lan, with nobody to hear": {lan: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, s, b := m0()
				network := &atHome{}
				a.lan, a.repeater = c.lan, network
				setHears(a, b, c.hears)
				net := memory.NewNetwork(memory.Datagram)
				for _, nd := range []*node{s, a, b} {
					nd.start(t, net)
				}
				if err := a.engine.SetRules(c.rules); err != nil {
					t.Fatal(err)
				}
				say(a, a.v4, "255.255.255.255:27015")
				bubble.Pass(time.Second)
				if network.got != c.want {
					t.Errorf("repeated %d times, want %d", network.got, c.want)
				}
				if len(c.rules.LocalNetwork) > 0 && !slices.Equal(network.networks, c.rules.LocalNetwork) {
					t.Errorf("to %v, want what is allowed", network.networks)
				}
			})
		})
	}
}

// A node that has nothing to repeat with, as on an OS without broadcasts, neither sends nor
// hears any.
func TestANodeWithoutBroadcastsOfItsOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, s, b := m0()
		b.repeater = &atHome{}
		setHears(a, b, true)
		setHears(b, a, true)
		net := memory.NewNetwork(memory.Datagram)
		for _, nd := range []*node{s, a, b} {
			nd.start(t, net)
		}
		ping(t, a, b.v4)
		say(a, a.v4, "255.255.255.255:27015")
		say(b, b.v4, "255.255.255.255:27015")
		if got := append(heard(a), heard(b)...); len(got) != 0 {
			t.Errorf("programs got %q", got)
		}
	})
}
