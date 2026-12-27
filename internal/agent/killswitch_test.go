package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

// The kill switch is in place while its toggle is on, or under the crash
// posture (split tunnel off or domestic-direct) while the connection is meant
// up, unless opted out; its rules are the entries, the direct
// destinations and the TUN while connected, and the local network, where it is allowed.
func TestKillSwitchSettingsDecide(t *testing.T) {
	for _, c := range []struct {
		name    string
		s       killSwitchSettings
		meantUp bool
		want    bool
	}{
		{"off", killSwitchSettings{failClosed: true}, true, false},
		{"on, down on purpose", killSwitchSettings{on: true}, false, true},
		{"off, meant up", killSwitchSettings{failClosed: true, splitTunnel: rules.SplitTunnelOff}, true, true},
		{"domestic-direct, meant up", killSwitchSettings{failClosed: true, splitTunnel: rules.SplitTunnelDomesticDirect}, true, true},
		{"off, disconnected", killSwitchSettings{failClosed: true, splitTunnel: rules.SplitTunnelOff}, false, false},
		{"off, opted out", killSwitchSettings{splitTunnel: rules.SplitTunnelOff}, true, false},
		{"space, meant up", killSwitchSettings{failClosed: true, splitTunnel: rules.SplitTunnelSpace}, true, false},
	} {
		if got := c.s.active(c.meantUp); got != c.want {
			t.Errorf("%s: active %v, want %v", c.name, got, c.want)
		}
	}

	entry := dataplane.DialedEndpoint{Address: netip.MustParseAddrPort("203.0.113.50:443")}
	direct := mustSet(t, "198.51.100.0/24", "2001:db8:d0::/48")
	up := &routetable.Exempt{TUN: "thinkpol0", Mark: routetable.Mark, Direct: direct, Upstreams: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53")}}
	down := killSwitchSettings{}.rules(killSwitchView{endpoints: []dataplane.DialedEndpoint{entry}})
	if down.TUN != "" || down.Mark != routetable.Mark || !down.Allow.Equal(mustSet(t, "203.0.113.50/32")) || down.Upstreams != nil {
		t.Errorf("down shape %+v %v", down, down.Allow.Prefixes())
	}
	lan := []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("fd00::/64")}
	conn := killSwitchSettings{allowLocalNetwork: true}.rules(killSwitchView{endpoints: []dataplane.DialedEndpoint{entry}, connected: up, tun: "thinkpol0", localNetwork: lan})
	for a, want := range map[string]bool{
		"203.0.113.50": true, "192.168.1.3": true, "fd00::3": true, "fe80::1": true, "ff02::fb": true,
		"192.168.2.3": false, "10.1.2.3": false, "fd00:0:0:1::3": false, "169.254.1.1": true,
	} {
		if got := conn.Allow.Contains(netip.MustParseAddr(a)); got != want {
			t.Errorf("the connected shape with the local network allowed lets %s out: %v, want %v", a, got, want)
		}
	}
	if !conn.Direct.Equal(direct) || conn.Allow.Contains(netip.MustParseAddr("198.51.100.7")) {
		t.Errorf("the direct destinations aren't the connected shape's Direct alone: %v, %v", conn.Direct.Prefixes(), conn.Allow.Prefixes())
	}
	if conn.Allow.Contains(netip.MustParseAddr("203.0.113.7")) || conn.TUN != "thinkpol0" || len(conn.Upstreams) != 1 {
		t.Errorf("connected shape %+v %v", conn, conn.Allow.Prefixes())
	}
	// Multicast of link-local and site-local scope only: mDNS and SSDP,
	// not what may be routed beyond the local network.
	for a, want := range map[string]bool{
		"224.0.0.251": true, "239.255.255.250": true, "255.255.255.255": true, "ff02::fb": true, "ff02::c": true, "ff05::c": true,
		"224.0.1.1": false, "233.252.0.1": false, "239.1.2.3": false, "ff0e::1": false, "ff08::1": false, "ff15::1": false,
	} {
		if got := conn.Allow.Contains(netip.MustParseAddr(a)); got != want {
			t.Errorf("allow_local_network lets %s out: %v, want %v", a, got, want)
		}
	}
	if !conn.NoDNS.IsEmpty() || !down.NoDNS.IsEmpty() {
		t.Errorf("DNS refused connected (%v) or down without the local network allowed (%v)", conn.NoDNS.Prefixes(), down.NoDNS.Prefixes())
	}
	// Down with the local network allowed, DNS to the local network is refused, an entry on it that
	// is also the local network's resolver included: on Linux its link's sockets
	// pass by their mark anyway; on macOS (no mark) only an entry whose
	// transport is on a DNS port is spared, or its link couldn't come up.
	lanEntries := []dataplane.DialedEndpoint{
		entry,
		{Address: netip.MustParseAddrPort("192.168.1.10:443")}, // and the local network's resolver
		{Address: netip.MustParseAddrPort("192.168.1.20:53")},
		{Address: netip.MustParseAddrPort("[fd00::853]:853")},
	}
	for _, c := range []struct {
		os     string
		marked bool
		spared []string
	}{{"linux", true, nil}, {"darwin", false, []string{"192.168.1.20", "fd00::853"}}} {
		downLAN := killSwitchSettings{allowLocalNetwork: true, marked: c.marked}.rules(killSwitchView{endpoints: lanEntries, localNetwork: lan})
		for _, a := range []string{"192.168.1.11", "fe80::1", "fd00::53", "192.168.1.10", "192.168.1.20", "fd00::853"} {
			want := !slices.Contains(c.spared, a)
			if got := downLAN.NoDNS.Contains(netip.MustParseAddr(a)); got != want {
				t.Errorf("%s, down with the local network allowed: DNS to %s refused %v, want %v", c.os, a, got, want)
			}
		}
		if downLAN.NoDNS.Contains(entry.Address.Addr()) {
			t.Errorf("%s: the NoDNS set reaches beyond the local network: %v", c.os, downLAN.NoDNS.Prefixes())
		}
		if !downLAN.Allow.Contains(netip.MustParseAddr("192.168.1.10")) || downLAN.Allow.Contains(netip.MustParseAddr("10.1.2.3")) {
			t.Errorf("%s: down with the local network allowed lets out %v", c.os, downLAN.Allow.Prefixes())
		}
	}
}

func mustSet(t *testing.T, prefixes ...string) *lists.Set {
	t.Helper()
	var b lists.Builder
	for _, p := range prefixes {
		if err := b.AddPrefix(netip.MustParsePrefix(p)); err != nil {
			t.Fatal(err)
		}
	}
	s, _ := b.Build()
	return s
}

// withKillSwitch runs device b on host's kill switch, with the node's
// kill switch defaults as given.
func withKillSwitch(host *memKillSwitches, set func(*Config)) deviceOpt {
	return deviceOpt{prepare: func(c *Config, p *Platform) {
		p.NewKillSwitch = host.new
		c.FailClosedAfterCrash = true
		if set != nil {
			set(c)
		}
	}}
}

// withSplitTunnel starts device b with the member's choice of p.
func withSplitTunnel(p rules.SplitTunnel) deviceOpt {
	return deviceOpt{node: func(n *Node) { n.preferences.SplitTunnel = splitTunnels[p].Enum() }}
}

// inPlace waits until host's kill switch holds what want says: nothing
// (nil), the down shape (TUN "") or the connected one.
func inPlace(t *testing.T, host *memKillSwitches, want string) *firewall.KillSwitchRules {
	t.Helper()
	var r *firewall.KillSwitchRules
	soon(t, func() bool {
		r = host.rules()
		switch want {
		case "none":
			return r == nil
		case "down":
			return r != nil && r.TUN == ""
		}
		return r != nil && r.TUN != ""
	})
	return r
}

// The toggle puts the kill switch in place at once and keeps it across
// a disconnect; connected it lets the TUN and the direct destinations
// out too; off removes it. The toggles go into preferences.pb.
func TestTheKillSwitchFollowsItsToggle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		host := &memKillSwitches{}
		b := startDevice(t, s, reg, false, withKillSwitch(host, nil))
		ctx := context.Background()

		b.tunnel(t, ConnectionStopped)
		if host.rules() != nil {
			t.Fatal("a kill switch in place with the toggle off, disconnected")
		}
		if err := b.node.SetKillSwitch(ctx, true); err != nil {
			t.Fatal(err)
		}
		down := inPlace(t, host, "down")
		if !down.Allow.Contains(s.listen.Addr()) || len(down.Allow.Ranges()) != 1 {
			t.Errorf("the down shape lets out %v, want the entry %v alone", down.Allow.Prefixes(), s.listen.Addr())
		}
		if st := b.node.Status().KillSwitch; !st.On || !st.Active || !st.Enforced {
			t.Errorf("status %+v", st)
		}
		if err := b.node.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		if up := inPlace(t, host, "connected"); !up.Allow.Contains(s.listen.Addr()) {
			t.Errorf("connected shape %+v", up)
		}
		if err := b.node.SetAllowLocalNetwork(ctx, true); err != nil {
			t.Fatal(err)
		}
		if !host.rules().Allow.Contains(netip.MustParseAddr("224.0.0.251")) {
			t.Error("local-network doesn't let mDNS out")
		}
		if err := b.node.Disconnect(ctx); err != nil {
			t.Fatal(err)
		}
		inPlace(t, host, "down")
		if err := b.node.SetKillSwitch(ctx, false); err != nil {
			t.Fatal(err)
		}
		inPlace(t, host, "none")
		if p := storedPreferences(t, b.node.cfg); p.KillSwitch == nil || p.GetKillSwitch() || !p.GetAllowLocalNetwork() {
			t.Errorf("stored %v", p)
		}
	})
}

// Under the off preset with the toggle off, the kill switch is in
// place while the connection is meant up, so a crash or a stop leaves it
// (in the down shape for a stop); a deliberate disconnect removes it.
// Opted out, it never goes in.
func TestTheCrashPostureHoldsWhileMeantUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		ctx := context.Background()

		host := &memKillSwitches{}
		b := startDevice(t, s, reg, true, withKillSwitch(host, nil), withSplitTunnel(rules.SplitTunnelOff))
		b.tunnel(t, ConnectionRunning)
		inPlace(t, host, "connected")
		if st := b.node.Status().KillSwitch; st.On || !st.Active {
			t.Errorf("status %+v, want held by the posture", st)
		}
		if err := b.node.Disconnect(ctx); err != nil {
			t.Fatal(err)
		}
		inPlace(t, host, "none")
		if err := b.node.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		inPlace(t, host, "connected")
		b.stop()
		select {
		case <-b.done:
		case <-time.After(10 * time.Second):
			t.Fatal("the node didn't stop")
		}
		b.done <- nil // for the cleanup
		if r := host.rules(); r == nil || r.TUN != "" {
			t.Errorf("a stop left %+v, want the down shape", r)
		}
		if !strings.Contains(b.log.String(), KillSwitchStopNote) {
			t.Errorf("the stop left the kill switch in place without warning:\n%s", b.log)
		}

		out := &memKillSwitches{}
		o := startDevice(t, s, reg, true, withKillSwitch(out, func(c *Config) { c.FailClosedAfterCrash = false }), withSplitTunnel(rules.SplitTunnelOff))
		o.tunnel(t, ConnectionRunning)
		bubble.Pass(killSwitchReapply)
		if st := o.node.Status().KillSwitch; out.rules() != nil || st.Active {
			t.Errorf("opted out, the kill switch went in: %+v", st)
		}
	})
}

// A device that runs nothing of its map, removed or asked for what it doesn't do, has
// no entry node to let out; a stop then is no disconnect either.
func TestTheCrashPostureHoldsWithoutASection(t *testing.T) {
	for name, tc := range map[string]struct {
		removedAtStart bool
		then           func(*testing.T, *testSpace) []byte
	}{
		"removed while running":  {then: func(t *testing.T, s *testSpace) []byte { return s.buildWithout(t, 2, s.b) }},
		"mismatch while running": {then: func(t *testing.T, s *testSpace) []byte { return s.buildBoth(t, 2, bRelays) }},
		"removed at the start":   {removedAtStart: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newTestSpace(t)
				_, reg := memoryRegistry(t)
				startNode(t, reg, s.a, s.verified(t, 1))
				host := &memKillSwitches{}
				b := startDevice(t, s, reg, true, withKillSwitch(host, nil), withSplitTunnel(rules.SplitTunnelOff), deviceOpt{prepare: func(c *Config, _ *Platform) {
					if tc.removedAtStart {
						writeFile(t, c.MapPath(), s.buildWithout(t, 1, s.b), 0o600)
					}
				}})
				if tc.then != nil {
					b.tunnel(t, ConnectionRunning)
					inPlace(t, host, "connected")
					b.maps <- tc.then(t, s)
				}
				st := b.tunnel(t, ConnectionRemoved)
				if r := inPlace(t, host, "down"); !r.Allow.IsEmpty() || !st.KillSwitch.Active || !st.KillSwitch.Enforced {
					t.Errorf("lets out %v, status %+v", r.Allow.Prefixes(), st.KillSwitch)
				}
				b.stop()
				if err := <-b.done; err != nil {
					t.Fatal(err)
				}
				b.done <- nil // for the cleanup
				if r := host.rules(); r == nil || r.TUN != "" || !r.Allow.IsEmpty() {
					t.Errorf("a stop left %+v", r)
				}
			})
		})
	}
}

// A Connect that fails leaves the device down on purpose, a start nobody asked for
// that fails is tried again: only the second still fails closed.
func TestTheCrashPostureFollowsAFailedStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		host := &memKillSwitches{}
		b := startDevice(t, s, reg, false, withKillSwitch(host, nil), withSplitTunnel(rules.SplitTunnelOff))
		b.failTUN <- struct{}{}
		if err := b.node.Connect(t.Context()); !errors.As(err, new(*StartError)) {
			t.Fatalf("got %v, want a StartError", err)
		}
		if st := b.node.Status(); st.Connection != ConnectionStopped || st.KillSwitch.Active || host.rules() != nil {
			t.Fatalf("after a failed Connect: %s, %+v, %+v", st.Connection, st.KillSwitch, host.rules())
		}
		if err := b.node.Connect(t.Context()); err != nil {
			t.Fatal(err)
		}
		b.maps <- s.buildWithout(t, 2, s.b)
		b.tunnel(t, ConnectionRemoved)
		b.failTUN <- struct{}{}
		b.maps <- s.build(t, 3)
		st := b.tunnel(t, ConnectionRetrying)
		if r := inPlace(t, host, "down"); !st.KillSwitch.Active || !r.Allow.Contains(s.listen.Addr()) {
			t.Fatalf("retrying: %+v, lets out %v", st.KillSwitch, r.Allow.Prefixes())
		}
		b.tunnel(t, ConnectionRunning)
		inPlace(t, host, "connected")
	})
}

// A change that moves the crash posture (a preset, a connect, a
// disconnect) returns once the kill switch followed it: the status it
// leaves, which the CLI prints, is the kill switch after the change, on
// the host and in Status, whether the data plane runs or the device waits
// for a section. The kill switch is slow here, so a reply ahead of it
// would show the one from before.
func TestAChangeReturnsWithTheKillSwitchItLeaves(t *testing.T) {
	ctx := context.Background()
	server := func(t *testing.T) (*testSpace, *transport.Registry) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		return s, reg
	}
	held := func(t *testing.T, step string, host *memKillSwitches, n *Node, active bool, shape string) {
		t.Helper()
		st := n.Status().KillSwitch
		r := host.rules()
		onHost := map[bool]string{true: "connected", false: "down"}[r != nil && r.TUN != ""]
		if r == nil {
			onHost = "none"
		}
		if st.On || st.Active != active || !st.Enforced || onHost != shape {
			t.Fatalf("%s: returned with %+v and %s on the host, want active %v and %s", step, st, onHost, active, shape)
		}
	}
	preset := func(t *testing.T, n *Node, p string) {
		t.Helper()
		if err := n.SetSplitTunnel(ctx, p); err != nil && !errors.Is(err, ErrSplitTunnelUnavailable) {
			t.Fatal(err)
		}
	}

	t.Run("running", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, reg := server(t)
			host := &memKillSwitches{}
			b := startDevice(t, s, reg, true, withKillSwitch(host, nil))
			b.tunnel(t, ConnectionRunning)
			inPlace(t, host, "none")
			host.slowBy(300 * time.Millisecond)

			preset(t, b.node, "off")
			held(t, "split-tunnel off", host, b.node, true, "connected")
			if err := b.node.Disconnect(ctx); err != nil {
				t.Fatal(err)
			}
			held(t, "disconnect", host, b.node, false, "none")
			if err := b.node.Connect(ctx); err != nil && !errors.Is(err, ErrSplitTunnelUnavailable) {
				t.Fatal(err)
			}
			held(t, "connect", host, b.node, true, "connected")
			preset(t, b.node, "space")
			held(t, "split-tunnel space", host, b.node, false, "none")
		})
	})

	t.Run("waiting for a section", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, reg := server(t)
			host := &memKillSwitches{}
			b := startDevice(t, s, reg, true, withKillSwitch(host, nil), deviceOpt{prepare: func(c *Config, _ *Platform) {
				writeFile(t, c.MapPath(), s.buildWithout(t, 1, s.b), 0o600)
			}})
			soon(t, func() bool { return b.node.Status().Removed })
			inPlace(t, host, "none")
			host.slowBy(300 * time.Millisecond)

			preset(t, b.node, "off")
			held(t, "split-tunnel off", host, b.node, true, "down")
			preset(t, b.node, "space")
			held(t, "split-tunnel space", host, b.node, false, "none")
		})
	})

	t.Run("failing", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, reg := server(t)
			host := &memKillSwitches{}
			b := startDevice(t, s, reg, true, withKillSwitch(host, nil))
			t.Cleanup(func() { host.failWith(nil); host.failCloseWith(nil); host.slowBy(0) })
			b.tunnel(t, ConnectionRunning)
			inPlace(t, host, "none")
			host.slowBy(300 * time.Millisecond)
			notEnforced := func(t *testing.T, step string, active bool, want KillSwitchError) {
				t.Helper()
				if st := b.node.Status().KillSwitch; st.Active != active || st.Enforced || st.Error != want {
					t.Fatalf("%s: returned with %+v, want active %v, not enforced: %s", step, st, active, want)
				}
			}

			host.failWith(errors.New("nftables says no"))
			preset(t, b.node, "off")
			notEnforced(t, "split-tunnel off", true, KillSwitchApplyFailed)
			host.failWith(nil)
			if err := b.node.SetAllowLocalNetwork(ctx, false); err != nil { // the loop's own retry may have run before failWith(nil)
				t.Fatal(err)
			}
			inPlace(t, host, "connected")
			soon(t, func() bool { return b.node.Status().KillSwitch.Enforced })
			host.failCloseWith(errors.New("nftables says no"))
			if err := b.node.Disconnect(ctx); err != nil {
				t.Fatal(err)
			}
			notEnforced(t, "disconnect", false, KillSwitchRemoveFailed)
		})
	})
}

// A start narrows what a crashed run left to the down shape before it
// connects, so it fails closed until connected again; a start that comes
// up disconnected with nothing meant removes it.
func TestAStartTakesOverACrashedRunsKillSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		crashed := &firewall.KillSwitchRules{TUN: "thinkpol0", Mark: routetable.Mark, Allow: mustSet(t, "0.0.0.0/0")}

		host := &memKillSwitches{}
		host.put(crashed)
		b := startDevice(t, s, reg, true, withKillSwitch(host, nil), withSplitTunnel(rules.SplitTunnelOff),
			deviceOpt{prepare: func(_ *Config, p *Platform) {
				p.NewTUN = func(string, int) (wgtun.Device, error) { return nil, errors.New("no TUN today") }
			}})
		select {
		case err := <-b.done:
			if err == nil {
				t.Fatal("the start didn't fail")
			}
			b.done <- nil // for the cleanup
		case <-time.After(10 * time.Second):
			t.Fatal("the start didn't return")
		}
		if r := host.rules(); r == nil || r.TUN != "" || r.Allow.Contains(netip.MustParseAddr("203.0.113.7")) || !r.Allow.Contains(s.listen.Addr()) {
			t.Errorf("after a failed start the kill switch holds %+v", r)
		}

		host2 := &memKillSwitches{}
		host2.put(crashed)
		startDevice(t, s, reg, false, withKillSwitch(host2, nil), withSplitTunnel(rules.SplitTunnelOff))
		inPlace(t, host2, "none")
	})
}

// A kill switch that can't be applied is reported and retried; it never
// fails a connect.
func TestAFailingKillSwitchIsReportedAndRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		host := &memKillSwitches{}
		host.failWith(errors.New("nftables says no"))
		b := startDevice(t, s, reg, true, withKillSwitch(host, func(c *Config) { c.Defaults.KillSwitch = true }))
		b.tunnel(t, ConnectionRunning)
		soon(t, func() bool {
			st := b.node.Status().KillSwitch
			return !st.Enforced && st.Error == KillSwitchApplyFailed
		})
		if h := b.node.Status().Health(); !slices.Contains(h.Problems, ProblemKillSwitch) {
			t.Errorf("health %+v, want %s", h, ProblemKillSwitch)
		}
		host.failWith(nil)
		if err := b.node.SetAllowLocalNetwork(context.Background(), false); err != nil { // any change retries at once
			t.Fatal(err)
		}
		inPlace(t, host, "connected")
		soon(t, func() bool { return b.node.Status().KillSwitch.Enforced })
	})
}

// pfSkip is the error the macOS kill switch returns while pf skips name
// (firewall.KillSwitch.Apply): the rules in place, passed around.
func pfSkip(name string) error {
	return fmt.Errorf("%w: firewall: pf skips %s (`set skip on`), so the kill switch never sees its packets", firewall.ErrKillSwitchOverridden, name)
}

// A kill switch pf passes around (macOS: an interface it skips) is
// reported as any failed apply: not enforced, apply_failed, the health's
// kill_switch_not_enforced and a warning naming the interface; the
// connect succeeds all the same, and a re-apply tick finds the skip gone.
func TestAKillSwitchPfSkipsIsReported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		host := &memKillSwitches{}
		host.failWith(pfSkip("en0"))
		b := startDevice(t, s, reg, true, withKillSwitch(host, func(c *Config) { c.Defaults.KillSwitch = true }),
			deviceOpt{prepare: func(_ *Config, p *Platform) { p.KillSwitchReapply = 200 * time.Millisecond }})
		b.tunnel(t, ConnectionRunning)
		soon(t, func() bool {
			st := b.node.Status().KillSwitch
			return st.Active && !st.Enforced && st.Error == KillSwitchApplyFailed
		})
		if h := b.node.Status().Health(); !slices.Contains(h.Problems, ProblemKillSwitch) {
			t.Errorf("health %+v, want %s", h, ProblemKillSwitch)
		}
		if !logMatches(b.log.String(), `level=WARN msg="kill switch not enforced, retrying" .*err=".*pf skips en0 `) {
			t.Errorf("no warning naming en0:\n%s", b.log.String())
		}
		host.failWith(nil)
		soon(t, func() bool { return b.node.Status().KillSwitch.Enforced })
		inPlace(t, host, "connected")
	})
}

// While a pf skip holds the kill switch's re-apply back (half a period,
// 5 s by default), the node's stop applies it all the same, whether it
// runs its section or waits for one (removed); so does a toggle, which
// then answers for what it found.
func TestAStopAndAToggleApplyAHeldKillSwitch(t *testing.T) {
	for _, removed := range []bool{false, true} {
		start := func(t *testing.T) (*deviceNode, *memKillSwitches) {
			t.Helper()
			s := newTestSpace(t)
			_, reg := memoryRegistry(t)
			host := &memKillSwitches{}
			host.failWith(pfSkip("en0"))
			opts := []deviceOpt{withKillSwitch(host, func(c *Config) { c.Defaults.KillSwitch = true })}
			if removed {
				opts = append(opts, deviceOpt{prepare: func(c *Config, _ *Platform) {
					writeFile(t, c.MapPath(), s.buildWithout(t, 1, s.b), 0o600)
				}})
			}
			b := startDevice(t, s, reg, false, opts...)
			soon(t, func() bool {
				st := b.node.Status()
				return st.Removed == removed && st.KillSwitch.Active && st.KillSwitch.Error == KillSwitchApplyFailed
			})
			return b, host
		}
		t.Run(fmt.Sprintf("removed %v: stop", removed), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, host := start(t)
				before := host.count()
				b.stop()
				select {
				case <-b.done:
				case <-time.After(10 * time.Second):
					t.Fatal("the node didn't stop")
				}
				b.done <- nil // for the cleanup
				if n := host.count(); n != before+1 {
					t.Errorf("the stop applied %d times, want once", n-before)
				}
			})
		})
		t.Run(fmt.Sprintf("removed %v: toggle", removed), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, host := start(t)
				host.failWith(nil)
				if err := b.node.SetKillSwitch(context.Background(), true); err != nil {
					t.Fatalf("on again with the skip gone: %v", err)
				}
			})
		})
	}
}

// skippedKillSwitch counts its Applies; while skip names an interface
// each one leaves the rules in place and fails as the macOS kill switch
// does on a pf skip, and while fail is set each fails leaving what was.
type skippedKillSwitch struct {
	applies, closes int
	skip            string
	fail            error
}

func (s *skippedKillSwitch) Apply(context.Context, firewall.KillSwitchRules) error {
	s.applies++
	switch {
	case s.fail != nil:
		return s.fail
	case s.skip != "":
		return pfSkip(s.skip)
	}
	return nil
}

func (s *skippedKillSwitch) Close() error { s.closes++; return nil }

// A pf skip (the rules in place, passed around) is applied again at the
// re-apply tick, not at every event in between: each Apply costs pfctl
// runs, and the skip is someone else's setting. The status stays
// apply_failed in between and the warning is logged once; the tick after
// the skip went finds it gone; other rules asked are applied at once.
// Any other failure, one that left the rules in place included (a
// read-back and the state kill that failed), is retried at every event,
// as before. A due call (the stop's, a toggle's) applies at once, and so
// does an on after an off.
func TestAKillSwitchInPlaceButFailingIsRetriedAtTheTick(t *testing.T) {
	const every = 10 * time.Second
	ks := &skippedKillSwitch{skip: "en0"}
	clock := time.Unix(1_000_000, 0)
	var log strings.Builder
	k := killSwitchKeeper{newKS: func() KillSwitch { return ks }, every: every, log: slog.New(slog.NewTextHandler(&log, nil)), now: func() time.Time { return clock }}
	r := firewall.KillSwitchRules{Mark: routetable.Mark, Allow: mustSet(t, "203.0.113.50/32")}
	stepDue := func(at time.Duration, rules firewall.KillSwitchRules, applies int, enforced, due bool) {
		t.Helper()
		clock = time.Unix(1_000_000, 0).Add(at)
		k.keep(context.Background(), true, rules, due)
		if ks.applies != applies {
			t.Fatalf("at %v: %d applies, want %d", at, ks.applies, applies)
		}
		if st := k.status(killSwitchSettings{on: true}, true); st.Enforced != enforced || !enforced && st.Error != KillSwitchApplyFailed {
			t.Fatalf("at %v: status %+v, want enforced %v", at, st, enforced)
		}
	}
	step := func(at time.Duration, rules firewall.KillSwitchRules, applies int, enforced bool) {
		t.Helper()
		stepDue(at, rules, applies, enforced, false)
	}
	step(50*time.Millisecond, r, 1, false)
	step(every/4, r, 1, false) // events between ticks
	step(every/2-time.Millisecond, r, 1, false)
	step(every+time.Millisecond, r, 2, false) // the tick
	step(every+every/4, r, 2, false)
	if n := strings.Count(log.String(), "pf skips en0"); n != 1 {
		t.Errorf("the skip warned %d times, want once:\n%s", n, log.String())
	}
	r2 := firewall.KillSwitchRules{Mark: routetable.Mark, Allow: mustSet(t, "203.0.113.51/32")}
	step(every+every/3, r2, 3, false) // other rules: at once
	ks.skip = ""
	step(every+every/2, r2, 3, false)           // gone, not yet seen
	step(2*every+time.Millisecond, r2, 4, true) // seen at the tick
	ks.fail = errors.New("pfctl: the load failed")
	step(3*every, r2, 5, false)
	step(3*every+every/4, r2, 6, false) // retried at every event
	step(3*every+every/3, r2, 7, false)
	ks.fail = fmt.Errorf("%w: firewall: list the kill switch's table: pfctl failed; DIOCBUSY: the device is busy", firewall.ErrKillSwitchInPlace)
	step(4*every, r2, 8, false)
	step(4*every+every/4, r2, 9, false) // in place, no skip: at every event too

	ks.fail, ks.skip = nil, "en0"
	step(5*every, r2, 10, false)
	step(5*every+every/8, r2, 10, false)          // held
	stepDue(5*every+every/4, r2, 11, false, true) // the stop's or a toggle's
	clock = time.Unix(1_000_000, 0).Add(5*every + every/3)
	k.keep(context.Background(), false, r2, false) // off
	if st := k.status(killSwitchSettings{}, false); !st.Enforced {
		t.Fatalf("off: status %+v, want enforced", st)
	}
	step(5*every+every/2, r2, 12, false) // on again, the same rules, within the hold
}

// A kill switch removed stays removed without another Close, at a due
// call too (every stop and toggle while off): the macOS Close runs pfctl
// under context.Background, and a hung one would hold the stop.
func TestARemovedKillSwitchIsClosedOnce(t *testing.T) {
	ks := &skippedKillSwitch{}
	k := killSwitchKeeper{newKS: func() KillSwitch { return ks }, log: slog.New(slog.DiscardHandler)}
	r := firewall.KillSwitchRules{Mark: routetable.Mark, Allow: mustSet(t, "203.0.113.50/32")}
	k.keep(context.Background(), true, r, false)
	for i, due := range []bool{false, true, false, true, true} {
		k.keep(context.Background(), false, r, due)
		if ks.closes != 1 {
			t.Fatalf("off %d (due %v): %d Closes, want 1", i, due, ks.closes)
		}
		if st := k.status(killSwitchSettings{}, false); !st.Enforced {
			t.Fatalf("off %d: status %+v, want enforced", i, st)
		}
	}
	k.keep(context.Background(), true, r, true)
	k.keep(context.Background(), false, r, true)
	if ks.applies != 2 || ks.closes != 2 {
		t.Fatalf("on and off again: %d applies, %d Closes, want 2 and 2", ks.applies, ks.closes)
	}
}

// A toggle answers for the kill switch it leaves: one not as meant
// (applying or removing it failed) is a KillSwitchNotEnforcedError with
// Status's reason, the toggle stored all the same; a node that stopped
// stores it for its next start and says ErrNotRunning.
func TestAToggleSaysWhetherTheKillSwitchIsEnforced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		host := &memKillSwitches{}
		b := startDevice(t, s, reg, false, withKillSwitch(host, nil))
		ctx := context.Background()
		b.tunnel(t, ConnectionStopped)

		notEnforced := func(err error, want KillSwitchError) bool {
			var ne *KillSwitchNotEnforcedError
			return errors.As(err, &ne) && ne.Reason == want && errors.Is(err, ErrKillSwitchNotEnforced)
		}
		host.failWith(errors.New("nftables says no"))
		if err := b.node.SetKillSwitch(ctx, true); !notEnforced(err, KillSwitchApplyFailed) {
			t.Fatalf("on while applying fails: %v, want %s", err, KillSwitchApplyFailed)
		}
		if st := b.node.Status().KillSwitch; !st.On || st.Enforced {
			t.Errorf("status %+v, want on, not enforced", st)
		}
		host.failWith(nil)
		if err := b.node.SetAllowLocalNetwork(ctx, false); err != nil {
			t.Fatalf("local network off once applying works: %v", err)
		}
		inPlace(t, host, "down")
		host.failCloseWith(errors.New("nftables says no"))
		if err := b.node.SetKillSwitch(ctx, false); !notEnforced(err, KillSwitchRemoveFailed) {
			t.Fatalf("off while removing fails: %v, want %s", err, KillSwitchRemoveFailed)
		}
		host.failCloseWith(nil)
		if err := b.node.SetKillSwitch(ctx, false); err != nil {
			t.Fatalf("off once removing works: %v", err)
		}
		inPlace(t, host, "none")

		b.stop()
		select {
		case <-b.done:
		case <-time.After(10 * time.Second):
			t.Fatal("the node didn't stop")
		}
		b.done <- nil // for the cleanup
		if err := b.node.SetKillSwitch(ctx, true); !errors.Is(err, ErrNotRunning) {
			t.Fatalf("on with the node stopped: %v, want ErrNotRunning", err)
		}
		if p := storedPreferences(t, b.node.cfg); !p.GetKillSwitch() {
			t.Errorf("the stopped node's toggle isn't stored: %v", p)
		}
	})
}

// A device removed from its space enforces its kill switch while it
// waits; once a newer map makes it a server, the host is left alone, so
// a toggle is refused as not applied instead of trusting what the kill
// switch was before. A map that makes it a device again enforces the
// toggle stored meanwhile.
func TestAToggleWhileTheMapMakesADeviceAServerIsNotApplied(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		host := &memKillSwitches{}
		b := startDevice(t, s, reg, false, withKillSwitch(host, nil), deviceOpt{prepare: func(c *Config, _ *Platform) {
			writeFile(t, c.MapPath(), s.buildWithout(t, 1, s.b), 0o600)
		}})
		ctx := context.Background()
		soon(t, func() bool { return b.node.Status().Removed })
		if err := b.node.SetKillSwitch(ctx, true); err != nil {
			t.Fatalf("on while removed: %v", err)
		}
		inPlace(t, host, "down")

		b.maps <- s.buildBoth(t, 2, bRelays)
		soon(t, func() bool { return b.node.Status().IsolationMismatch })
		for _, on := range []bool{false, true, false} {
			err := b.node.SetKillSwitch(ctx, on)
			var ne *KillSwitchNotEnforcedError
			if !errors.As(err, &ne) || ne.Reason != KillSwitchNotApplied {
				t.Fatalf("%s while mismatched: %v, want %s", onOff(on), err, KillSwitchNotApplied)
			}
			if st := b.node.Status().KillSwitch; st.On != on || st.Enforced || st.Error != KillSwitchNotApplied {
				t.Fatalf("status after %s: %+v, want not applied", onOff(on), st)
			}
		}
		if host.rules() == nil {
			t.Fatal("the mismatched node touched the host's kill switch")
		}

		b.maps <- s.build(t, 3)
		inPlace(t, host, "none")
		soon(t, func() bool { st := b.node.Status().KillSwitch; return st.Enforced && st.Error == "" && !st.On })
	})
}

// A map that moves a waiting device into or out of mismatch brings the
// kill switch's status along with it, not at the next re-apply
// (killSwitchReapply): Status never shows the mismatch and a kill switch
// status from before it together.
func TestTheKillSwitchStatusFollowsAMismatchAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		host := &memKillSwitches{}
		b := startDevice(t, s, reg, false, withKillSwitch(host, nil), deviceOpt{prepare: func(c *Config, _ *Platform) {
			writeFile(t, c.MapPath(), s.buildWithout(t, 1, s.b), 0o600)
		}})
		ctx := context.Background()
		soon(t, func() bool { return b.node.Status().Removed })
		if err := b.node.SetKillSwitch(ctx, true); err != nil {
			t.Fatalf("on while removed: %v", err)
		}
		inPlace(t, host, "down")

		b.maps <- s.buildBoth(t, 2, bRelays)
		soon(t, func() bool { return b.node.Status().IsolationMismatch })
		if st := b.node.Status().KillSwitch; st.Enforced || st.Error != KillSwitchNotApplied {
			t.Fatalf("made a server: kill switch %+v, want not applied", st)
		}

		b.maps <- s.buildWithout(t, 3, s.b)
		soon(t, func() bool { st := b.node.Status(); return st.Removed && !st.IsolationMismatch })
		if st := b.node.Status().KillSwitch; !st.Enforced || st.Error != "" || !st.On {
			t.Fatalf("removed again: kill switch %+v, want on and enforced", st)
		}
		inPlace(t, host, "down")
	})
}

// countingKillSwitch counts its Applies, keeps the direct timeout set
// and the one set when it was first applied, and fails each Close with
// closeErr.
type countingKillSwitch struct {
	applies      int
	direct       time.Duration
	firstApplied time.Duration
	closeErr     error
}

func (c *countingKillSwitch) SetDirectTimeout(d time.Duration) { c.direct = d }

func (c *countingKillSwitch) Apply(context.Context, firewall.KillSwitchRules) error {
	if c.applies == 0 {
		c.firstApplied = c.direct
	}
	c.applies++
	return nil
}

func (c *countingKillSwitch) Close() error { return c.closeErr }

// The kill switch in place is applied again at every re-apply tick, the
// tick handled a little after it fired included: on Linux that renews the
// direct destinations well within firewall.DirectTimeout. The period is
// killSwitchReapply unless the host sets one (the lab's shorter one).
func TestTheKillSwitchIsReappliedAtEveryTick(t *testing.T) {
	for _, host := range []DeviceHost{{}, {KillSwitchReapply: 2 * time.Second}} {
		every := host.reapplyEvery()
		ks := &countingKillSwitch{}
		clock := time.Unix(1_000_000, 0)
		k := killSwitchKeeper{newKS: func() KillSwitch { return ks }, every: every, log: slog.New(slog.DiscardHandler), now: func() time.Time { return clock }}
		r := firewall.KillSwitchRules{Mark: routetable.Mark, Allow: mustSet(t, "203.0.113.50/32")}
		tick := clock
		for i := range 6 {
			// The node loop handles a tick late, by more or less each time.
			clock = tick.Add(time.Duration(50-49*(i%2)) * time.Millisecond)
			k.keep(context.Background(), true, r, false)
			if ks.applies != i+1 {
				t.Fatalf("every %v, tick %d: %d applies, want %d", every, i, ks.applies, i+1)
			}
			clock = tick.Add(every / 4) // another event between ticks
			k.keep(context.Background(), true, r, false)
			if ks.applies != i+1 {
				t.Fatalf("every %v: an event %v after tick %d applied it again", every, every/4, i)
			}
			tick = tick.Add(every)
		}
	}
	for set, want := range map[time.Duration]time.Duration{0: killSwitchReapply, 2 * time.Second: 2 * time.Second, time.Hour: killSwitchReapply} {
		if d := (DeviceHost{KillSwitchReapply: set}).reapplyEvery(); d != want {
			t.Errorf("the period set to %v: %v, want %v", set, d, want)
		}
	}
	if firewall.DirectTimeout < 2*killSwitchReapply {
		t.Errorf("firewall.DirectTimeout %v leaves no stall margin over a %v re-apply", firewall.DirectTimeout, killSwitchReapply)
	}
}

// The kill switch a node makes gets a direct timeout of three re-apply
// periods: 30 s, firewall.DirectTimeout, unless a lab host shortened the
// period.
func TestTheKillSwitchDirectTimeoutIsThreePeriods(t *testing.T) {
	s := newTestSpace(t)
	cfg := testConfig(s.nodeDir(t, s.b, 1))
	for set, want := range map[time.Duration]time.Duration{0: 30 * time.Second, 2 * time.Second: 6 * time.Second, time.Hour: 30 * time.Second} {
		ks := &countingKillSwitch{}
		plat := testPlatform()
		plat.NewKillSwitch = func() KillSwitch { return ks }
		plat.KillSwitchReapply = set
		n, err := Prepare(cfg, Logs{}, plat)
		if err != nil {
			t.Fatal(err)
		}
		n.ks.keep(context.Background(), true, firewall.KillSwitchRules{Mark: routetable.Mark, Allow: mustSet(t, "203.0.113.50/32")}, false)
		if ks.applies != 1 || ks.firstApplied != want {
			t.Errorf("the period set to %v: %d applies, direct timeout %v at the first, want %v", set, ks.applies, ks.firstApplied, want)
		}
	}
	// A removal that fails keeps the kill switch it made to remove a
	// previous run's; the next want applies that one, timeout and all.
	ks := &countingKillSwitch{closeErr: errors.New("nft: busy")}
	k := killSwitchKeeper{newKS: func() KillSwitch { return ks }, every: 2 * time.Second, log: slog.New(slog.DiscardHandler)}
	k.keep(context.Background(), false, firewall.KillSwitchRules{}, false)
	k.keep(context.Background(), true, firewall.KillSwitchRules{Mark: routetable.Mark, Allow: mustSet(t, "203.0.113.50/32")}, false)
	if ks.applies != 1 || ks.firstApplied != 6*time.Second {
		t.Errorf("after a failed removal: %d applies, direct timeout %v at the first, want 6s", ks.applies, ks.firstApplied)
	}
	if firewall.DirectTimeout != 30*time.Second {
		t.Errorf("firewall.DirectTimeout is %v, the design's 30 s", firewall.DirectTimeout)
	}
}

// scriptedKillSwitch answers each Apply with the next of errs (nil once
// they run out), putting the rules in place unless the error says
// nothing changed, and each Close with closeErr.
type scriptedKillSwitch struct {
	in       *firewall.KillSwitchRules
	errs     []error
	closeErr error
}

func (s *scriptedKillSwitch) Apply(_ context.Context, r firewall.KillSwitchRules) error {
	var err error
	if len(s.errs) > 0 {
		err, s.errs = s.errs[0], s.errs[1:]
	}
	if err == nil || errors.Is(err, firewall.ErrKillSwitchInPlace) {
		s.in = &r
	}
	return err
}

func (s *scriptedKillSwitch) Close() error {
	if s.closeErr == nil {
		s.in = nil
	}
	return s.closeErr
}

// The stop warns whenever rules are in place, an Apply that put them
// there but failed (bridges unlisted on Linux, a read-back that failed on
// macOS) included, and is reported failed all the same; it says nothing
// when nothing was ever put in place or a Close removed it.
func TestAStopWarnsWhileRulesAreInPlace(t *testing.T) {
	r := firewall.KillSwitchRules{Mark: routetable.Mark, Allow: mustSet(t, "203.0.113.50/32")}
	inPlace := fmt.Errorf("%w: the bridges can't be listed", firewall.ErrKillSwitchInPlace)
	refused := errors.New("the load failed")
	for _, c := range []struct {
		name  string
		ks    *scriptedKillSwitch
		steps []bool // keep(want)
		warn  bool
	}{
		{"in place with an error", &scriptedKillSwitch{errs: []error{inPlace}}, []bool{true}, true},
		{"in place with an error, then again", &scriptedKillSwitch{errs: []error{inPlace, inPlace}}, []bool{true, true}, true},
		{"applied, then a failure that left it", &scriptedKillSwitch{errs: []error{nil, refused}}, []bool{true, true}, true},
		{"never in place", &scriptedKillSwitch{errs: []error{refused}}, []bool{true}, false},
		{"in place with an error, then removed", &scriptedKillSwitch{errs: []error{inPlace}}, []bool{true, false}, false},
		{"in place, the removal failed", &scriptedKillSwitch{errs: []error{inPlace}, closeErr: refused}, []bool{true, false}, true},
	} {
		var log strings.Builder
		k := killSwitchKeeper{newKS: func() KillSwitch { return c.ks }, log: slog.New(slog.NewTextHandler(&log, nil))}
		for _, want := range c.steps {
			k.keep(context.Background(), want, r, false)
		}
		if errors.Is(k.failed, firewall.ErrKillSwitchInPlace) {
			if st := k.status(killSwitchSettings{on: true}, true); st.Enforced || st.Error != KillSwitchApplyFailed {
				t.Errorf("%s: status %+v, want apply_failed", c.name, st)
			}
		}
		if (c.ks.in != nil) != c.warn {
			t.Fatalf("%s: the script left %v in place: the case proves nothing", c.name, c.ks.in)
		}
		k.warnLeftInPlace()
		if got := strings.Contains(log.String(), KillSwitchStopNote); got != c.warn {
			t.Errorf("%s: warned %v, want %v:\n%s", c.name, got, c.warn, log.String())
		}
	}
}

// A start narrows a crashed run's kill switch before it restores the
// host: once the OS's resolvers are back, the crashed run's connected
// shape (on macOS, DNS to the direct upstreams from any socket) is gone.
func TestAStartNarrowsTheKillSwitchBeforeRestoringTheHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		host := &memKillSwitches{}
		host.put(&firewall.KillSwitchRules{TUN: "thinkpol0", Mark: routetable.Mark, Allow: mustSet(t, "0.0.0.0/0"),
			Upstreams: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53")}})
		atRestore := make(chan *firewall.KillSwitchRules, 4)
		b := startDevice(t, s, reg, true, withKillSwitch(host, nil), withSplitTunnel(rules.SplitTunnelOff),
			deviceOpt{prepare: func(_ *Config, p *Platform) {
				p.RestoreDNS = func() error { atRestore <- host.rules(); return nil }
			}})
		select {
		case r := <-atRestore:
			if r == nil || r.TUN != "" || r.Upstreams != nil || r.Allow.Contains(netip.MustParseAddr("203.0.113.7")) {
				t.Errorf("the OS's resolvers were restored with the kill switch holding %+v, want the down shape", r)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the start restored no resolver configuration")
		}
		b.tunnel(t, ConnectionRunning)
	})
}

// A slow first start (here a TUN that hangs, then fails) under the crash
// posture holds the kill switch; a disconnect sent while it hangs, and
// waited on until the start fails (ErrNotRunning), is still recorded, so
// the next start comes up disconnected and removes it. Only the slow
// case: a start that fails at once serves the local API for
// milliseconds, so a disconnect almost never reaches it (`sudo thinkpol
// rollback` or the uninstall is the way out then).
func TestADisconnectWaitedOutThroughAFailingStartIsHonouredAtTheNextStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		host := &memKillSwitches{}
		rec := &memConnectRecord{}
		_ = rec.Save(true) // the member connected earlier in this boot
		service := func(c *Config, p *Platform) { c.Service, p.ConnectRecord = true, rec }
		inTUN, release := make(chan struct{}), make(chan struct{})
		entered, released := sync.OnceFunc(func() { close(inTUN) }), sync.OnceFunc(func() { close(release) })
		b := startDevice(t, s, reg, true, withKillSwitch(host, nil), withSplitTunnel(rules.SplitTunnelOff),
			deviceOpt{prepare: func(c *Config, p *Platform) {
				service(c, p)
				p.NewTUN = func(string, int) (wgtun.Device, error) {
					entered()
					<-release
					return nil, errors.New("no TUN today")
				}
			}})
		t.Cleanup(released) // before the node's cleanup waits for it
		<-inTUN
		inPlace(t, host, "down")
		disconnected := make(chan error, 1)
		go func() { disconnected <- b.node.Disconnect(context.Background()) }()
		soon(t, func() bool { c, ok, _ := rec.Load(); return ok && !c })
		released()
		select {
		case err := <-b.done:
			if err == nil {
				t.Fatal("the start didn't fail")
			}
			b.done <- nil // for the cleanup
		case <-time.After(10 * time.Second):
			t.Fatal("the start didn't return")
		}
		if err := <-disconnected; !errors.Is(err, ErrNotRunning) {
			t.Errorf("Disconnect: %v, want ErrNotRunning", err)
		}
		inPlace(t, host, "down") // the crash posture holds while the agent is down

		next := startDevice(t, s, reg, true, withKillSwitch(host, nil), withSplitTunnel(rules.SplitTunnelOff), deviceOpt{prepare: service})
		next.tunnel(t, ConnectionStopped)
		inPlace(t, host, "none")
	})
}

// A disconnect whose caller gives up (Ctrl-C) before the busy node took
// it leaves the record as the node's own choice: the node goes on
// connecting, and so would a restart in this boot.
func TestADisconnectTheCallerAbandonsLeavesTheNodesChoiceRecorded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		host := &memKillSwitches{}
		rec := &memConnectRecord{}
		_ = rec.Save(true) // the member connected earlier in this boot
		inTUN, release := make(chan struct{}), make(chan struct{})
		entered, released := sync.OnceFunc(func() { close(inTUN) }), sync.OnceFunc(func() { close(release) })
		b := startDevice(t, s, reg, true, withKillSwitch(host, nil), withSplitTunnel(rules.SplitTunnelOff),
			deviceOpt{prepare: func(c *Config, p *Platform) {
				c.Service, p.ConnectRecord = true, rec
				virtual := p.NewTUN
				p.NewTUN = func(name string, mtu int) (wgtun.Device, error) {
					entered()
					<-release
					return virtual(name, mtu)
				}
			}})
		t.Cleanup(released) // before the node's cleanup waits for it
		<-inTUN
		ctx, cancel := context.WithCancel(context.Background())
		disconnected := make(chan error, 1)
		go func() { disconnected <- b.node.Disconnect(ctx) }()
		soon(t, func() bool { c, ok, _ := rec.Load(); return ok && !c })
		cancel()
		if err := <-disconnected; !errors.Is(err, context.Canceled) {
			t.Errorf("Disconnect: %v, want context.Canceled", err)
		}
		if c, ok, _ := rec.Load(); !ok || !c {
			t.Error("the record says disconnected while the node goes on connecting")
		}
		released()
		b.tunnel(t, ConnectionRunning)
		if c, _, _ := rec.Load(); !c {
			t.Error("the record says disconnected with the node connected")
		}
		inPlace(t, host, "up")
	})
}

// A server starting on a host a device run left its kill switch and resolver
// configuration on removes them, also while its map still makes it a device: the
// kill switch would refuse the server's traffic.
func TestAServerStartRemovesWhatADeviceRunLeft(t *testing.T) {
	s := newTestSpace(t)
	for name, id := range map[string]NodeKeys{"a closed off node's section": s.a, "a member's section": s.b} {
		t.Run(name, func(t *testing.T) {
			host := &memKillSwitches{}
			host.put(&firewall.KillSwitchRules{Mark: routetable.Mark, Allow: mustSet(t, "203.0.113.50/32")})
			plat := testPlatform()
			plat.NewKillSwitch = host.new
			restored := false
			plat.RestoreDNS = func() error { restored = true; return nil }
			n, err := Prepare(serverConfig(s.nodeDir(t, id, 1)), Logs{}, plat)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			n.takeHost(ctx, nil, make(chan []byte))
			if r := host.rules(); r != nil || !restored {
				t.Errorf("still in place: kill switch %+v, resolver restored %v", r, restored)
			}
		})
	}
}

// Before the node runs, the kill switch is reported not applied yet, not
// enforced: nothing has been put as meant; the health leaves that to the
// start.
func TestAKillSwitchNotAppliedYetIsSaidSo(t *testing.T) {
	s := newTestSpace(t)
	plat := testPlatform()
	plat.NewKillSwitch = (&memKillSwitches{}).new
	cfg := testConfig(s.nodeDir(t, s.b, 1))
	cfg.Defaults.KillSwitch = true
	n, err := Prepare(cfg, Logs{}, plat)
	if err != nil {
		t.Fatal(err)
	}
	st := n.Status()
	if k := st.KillSwitch; k.Enforced || k.Error != KillSwitchNotApplied || !k.On {
		t.Errorf("kill switch before the start: %+v, want on, not applied", k)
	}
	if slices.Contains(st.Health().Problems, ProblemKillSwitch) {
		t.Errorf("health %+v counts a kill switch not applied yet as failed", st.Health())
	}
}
