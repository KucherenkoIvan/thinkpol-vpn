package domain_test

import (
	"fmt"
	"net/netip"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

var (
	toggled = domain.KillSwitchSettings{On: true}
	// posture is the crash posture of a split tunnel that isn't the space's.
	posture = domain.KillSwitchSettings{FailClosed: true}
)

func TestWhenTheKillSwitchHolds(t *testing.T) {
	for from, connect := range in {
		for name, tc := range map[string]struct {
			s    domain.KillSwitchSettings
			want bool
		}{
			"on":                               {toggled, true},
			"on in mode lan":                   {domain.KillSwitchSettings{On: true, ModeLAN: true}, false},
			"crash posture":                    {posture, from != stopped},
			"crash posture in mode lan":        {domain.KillSwitchSettings{FailClosed: true, ModeLAN: true}, false},
			"crash posture opted out":          {domain.KillSwitchSettings{}, false},
			"off with the space's split rules": {domain.KillSwitchSettings{FailClosed: true, SpaceSplitTunnel: true}, false},
		} {
			c := connect()
			if got := c.Holds(tc.s); got != tc.want {
				t.Errorf("%s, %s: holds %v, want %v", from, name, got, tc.want)
			}
			// A stop is no disconnect, and leaves what a crash would.
			c.End()
			if got := c.Holds(tc.s); got != tc.want {
				t.Errorf("%s, %s, then ended: holds %v, want %v", from, name, got, tc.want)
			}
		}
	}
}

// Whatever is asked in whatever order, the crash posture holds from the moment the
// connection is meant up until a disconnect, or a Connect that failed; a changed mode
// holds until its start ended; and nothing holds after a quit.
func TestNoOrderOfMovesOpensTheKillSwitch(t *testing.T) {
	moves := []struct {
		name string
		do   func(*domain.Connection)
	}{
		{"connect", func(c *domain.Connection) { _, _ = c.Connect(false) }},
		{"connect while out", func(c *domain.Connection) { _, _ = c.Connect(true) }},
		{"disconnect", func(c *domain.Connection) { _, _ = c.Disconnect() }},
		{"map", func(c *domain.Connection) { _, _ = c.MapTaken(false) }},
		{"map it is out of", func(c *domain.Connection) { _, _ = c.MapTaken(true) }},
		{"retry due", func(c *domain.Connection) { c.RetryDue() }},
		{"mode changed", func(c *domain.Connection) { c.ModeChanged() }},
		{"started", func(c *domain.Connection) { _ = c.Started() }},
		{"start failed", func(c *domain.Connection) { _ = c.StartFailed() }},
		{"quit", func(c *domain.Connection) { _ = c.Quit() }},
	}
	const steps = 5
	total := 1
	for range steps {
		total *= len(moves)
	}
	for n := range total {
		c, path := domain.NewConnection(true, false), []string{}
		for i := n; len(path) < steps; i /= len(moves) {
			m := moves[i%len(moves)]
			before, held := c.State(), c.Holds(posture)
			m.do(c)
			path = append(path, m.name)
			opened := held && !c.Holds(posture)
			asked := m.name == "disconnect" || m.name == "quit" || m.name == "start failed" && c.State() == stopped
			changing := m.name == "mode changed" && (before == running || before == retrying)
			switch {
			case opened && !asked:
				t.Fatalf("%q opened the kill switch", path)
			case c.State() != stopped && !c.HasQuit() && !c.Holds(posture):
				t.Fatalf("%q: %s, and nothing holds", path, c.State())
			case changing && !c.Holds(domain.KillSwitchSettings{}):
				t.Fatalf("%q: nothing holds while the mode changes", path)
			case (m.name == "started" || m.name == "start failed") && c.State() != starting && c.Holds(domain.KillSwitchSettings{}):
				t.Fatalf("%q: held with nothing asking for it", path)
			case m.name == "disconnect" && c.State() == stopped && c.Holds(posture):
				t.Fatalf("%q: held after a disconnect", path)
			case m.name == "quit" && before == stopped && (c.Holds(posture) || c.Holds(toggled)):
				t.Fatalf("%q: held after a quit", path)
			}
			if c.HasQuit() {
				break // the node has ended
			}
		}
	}
}

func TestWhatMayLeave(t *testing.T) {
	entry := netip.MustParseAddrPort("203.0.113.50:443")
	lan := []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("fd00::/64")}
	open := domain.KillSwitchSettings{On: true, AllowLocalNetwork: true, LinksMarked: true}
	for from, connect := range in {
		for _, routed := range []bool{true, false} {
			c, tunnel := connect(), from == running && routed
			shut := c.MayLeave(toggled, routed, []netip.AddrPort{entry}, lan)
			if p := shut.Allow.Prefixes(); shut.Tunnel != tunnel || len(p) != 1 || p[0].Addr() != entry.Addr() || !shut.NoDNS.IsEmpty() {
				t.Errorf("%s, routed %v: %+v lets out %v, want the entry node and tunnel %v", from, routed, shut, p, tunnel)
			}
			if l := c.MayLeave(toggled, routed, nil, lan); !l.Allow.IsEmpty() {
				t.Errorf("%s with no entry node lets out %v", from, l.Allow.Prefixes())
			}
			l := c.MayLeave(open, routed, []netip.AddrPort{entry}, lan)
			for a, want := range map[string]bool{"203.0.113.50": true, "192.168.1.3": true, "fd00::3": true, "192.168.2.3": false, "203.0.113.7": false,
				// mDNS, SSDP and what else stays on the local network, not what may be routed beyond it.
				"fe80::1": true, "169.254.1.1": true, "224.0.0.251": true, "239.255.255.250": true, "255.255.255.255": true, "ff02::fb": true, "ff05::c": true,
				"224.0.1.1": false, "233.252.0.1": false, "239.1.2.3": false, "ff0e::1": false, "ff08::1": false, "ff15::1": false} {
				if got := l.Allow.Contains(netip.MustParseAddr(a)); got != want {
					t.Errorf("%s with the local network allowed lets %s out: %v, want %v", from, a, got, want)
				}
			}
			if l.NoDNS.Contains(netip.MustParseAddr("192.168.1.3")) == tunnel || l.NoDNS.Contains(entry.Addr()) {
				t.Errorf("%s, routed %v: no DNS to %v", from, routed, l.NoDNS.Prefixes())
			}
		}
	}
}

// An entry node on the local network may be its resolver too: it gets no DNS either,
// but for one whose link couldn't come up without.
func TestAnEntryNodeOnTheLocalNetworkGetsNoDNS(t *testing.T) {
	entries := []netip.AddrPort{netip.MustParseAddrPort("192.168.1.10:443"), netip.MustParseAddrPort("192.168.1.20:53"), netip.MustParseAddrPort("[fd00::853]:853")}
	lan := []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("fd00::/64")}
	for marked, spared := range map[bool][]string{true: nil, false: {"192.168.1.20", "fd00::853"}} {
		l := in[starting]().MayLeave(domain.KillSwitchSettings{On: true, AllowLocalNetwork: true, LinksMarked: marked}, false, entries, lan)
		for _, e := range entries {
			if want := !slices.Contains(spared, e.Addr().String()); l.NoDNS.Contains(e.Addr()) != want {
				t.Error(fmt.Sprintf("links marked %v:", marked), "DNS to", e, "refused", !want, "want", want)
			}
		}
	}
}

// Of the networks the device is on, only private ones go direct, and none that overlaps the
// space's.
func TestTheLocalNetworkIsWhatTheDeviceIsOn(t *testing.T) {
	var attached []netip.Prefix
	for _, p := range []string{"192.168.1.0/24", "fe80::/64", "203.0.113.0/24", "100.64.7.0/24", "fd00:1:2:3::/64", "10.0.0.7/32", "8.0.0.0/5", "192.168.1.0/24", "10.0.0.0/8"} {
		attached = append(attached, netip.MustParsePrefix(p))
	}
	s := netmap.Section{Node: netmap.NodeSettings{IPv4Network: netip.MustParsePrefix("100.64.0.0/10"), IPv6Network: netip.MustParsePrefix("fd00:1:2::/48")}}
	allowed := domain.KillSwitchSettings{AllowLocalNetwork: true}
	for k, want := range map[domain.KillSwitchSettings][]netip.Prefix{
		allowed: {attached[8], attached[0]}, {}: nil, {AllowLocalNetwork: true, ModeLAN: true}: nil,
	} {
		if got := k.LocalNetwork(s, func() []netip.Prefix { return attached }); !slices.Equal(got, want) {
			t.Errorf("%+v: %v, want %v", k, got, want)
		}
	}
}

func TestWhetherTheRouterMayBeAsked(t *testing.T) {
	for _, tc := range []struct {
		s    domain.KillSwitchSettings
		want bool
	}{
		{domain.KillSwitchSettings{}, true},
		{toggled, false},
		{posture, false},
		{domain.KillSwitchSettings{On: true, AllowLocalNetwork: true}, true},
		{domain.KillSwitchSettings{On: true, ModeLAN: true}, true},
	} {
		if got := tc.s.AllowsRouter(); got != tc.want {
			t.Errorf("%+v: %v, want %v", tc.s, got, tc.want)
		}
	}
}
