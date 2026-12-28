package agent

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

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
	return deviceOpt{node: func(n *Node) { _ = n.state.choices.Change(domain.Choices{SplitTunnel: &p}) }}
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

		b.tunnel(t, domain.ConnectionStopped)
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
		if p := domain.Settle(storedChoices(t, b.node.cfg), domain.Choices{KillSwitch: new(true)}, domain.Choices{}); p.KillSwitch || !p.AllowLocalNetwork {
			t.Errorf("stored %v", p)
		}
	})
}

// Under the off preset with the toggle off, the kill switch is in
// place while the connection is meant up, so a crash or a stop leaves it
// (in the down shape for a stop), removed from the space too, with no entry
// node to let out then; a deliberate disconnect removes it.
// Opted out, it never goes in.
func TestTheCrashPostureHoldsWhileMeantUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		ctx := context.Background()

		host := &memKillSwitches{}
		b := startDevice(t, s, reg, true, withKillSwitch(host, nil), withSplitTunnel(rules.SplitTunnelOff))
		b.tunnel(t, domain.ConnectionRunning)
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
		b.maps <- s.buildWithout(t, 2, s.b)
		b.tunnel(t, domain.ConnectionRemoved)
		if r := inPlace(t, host, "down"); !r.Allow.IsEmpty() {
			t.Errorf("removed, it lets out %v", r.Allow.Prefixes())
		}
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
		o.tunnel(t, domain.ConnectionRunning)
		bubble.Pass(reapplyEvery)
		if st := o.node.Status().KillSwitch; out.rules() != nil || st.Active {
			t.Errorf("opted out, the kill switch went in: %+v", st)
		}
	})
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
		if err := b.node.Connect(t.Context()); !errors.As(err, new(*domain.StartFailedError)) {
			t.Fatalf("got %v, want a StartError", err)
		}
		if st := b.node.Status(); st.Connection != domain.ConnectionStopped || st.KillSwitch.Active || host.rules() != nil {
			t.Fatalf("after a failed Connect: %s, %+v, %+v", st.Connection, st.KillSwitch, host.rules())
		}
		if err := b.node.Connect(t.Context()); err != nil {
			t.Fatal(err)
		}
		b.maps <- s.buildWithout(t, 2, s.b)
		b.tunnel(t, domain.ConnectionRemoved)
		b.failTUN <- struct{}{}
		b.maps <- s.build(t, 3)
		st := b.tunnel(t, domain.ConnectionRetrying)
		if r := inPlace(t, host, "down"); !st.KillSwitch.Active || !r.Allow.Contains(s.listen.Addr()) {
			t.Fatalf("retrying: %+v, lets out %v", st.KillSwitch, r.Allow.Prefixes())
		}
		b.tunnel(t, domain.ConnectionRunning)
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
		if err := n.SetSplitTunnel(ctx, p); err != nil && !errors.Is(err, domain.ErrSplitTunnelUnavailable) {
			t.Fatal(err)
		}
	}

	t.Run("running", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, reg := server(t)
			host := &memKillSwitches{}
			b := startDevice(t, s, reg, true, withKillSwitch(host, nil))
			b.tunnel(t, domain.ConnectionRunning)
			inPlace(t, host, "none")
			host.slowBy(300 * time.Millisecond)

			preset(t, b.node, "off")
			held(t, "split-tunnel off", host, b.node, true, "connected")
			if err := b.node.Disconnect(ctx); err != nil {
				t.Fatal(err)
			}
			held(t, "disconnect", host, b.node, false, "none")
			if err := b.node.Connect(ctx); err != nil && !errors.Is(err, domain.ErrSplitTunnelUnavailable) {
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
			b.tunnel(t, domain.ConnectionRunning)
			inPlace(t, host, "none")
			host.slowBy(300 * time.Millisecond)
			notEnforced := func(t *testing.T, step string, active bool, want domain.KillSwitchError) {
				t.Helper()
				if st := b.node.Status().KillSwitch; st.Active != active || st.Enforced || st.Error != want {
					t.Fatalf("%s: returned with %+v, want active %v, not enforced: %s", step, st, active, want)
				}
			}

			host.failWith(errors.New("nftables says no"))
			preset(t, b.node, "off")
			notEnforced(t, "split-tunnel off", true, domain.KillSwitchApplyFailed)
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
			notEnforced(t, "disconnect", false, domain.KillSwitchRemoveFailed)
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
		b := startDevice(t, s, reg, true, withKillSwitch(host, func(c *Config) { c.Defaults.KillSwitch = new(true) }))
		b.tunnel(t, domain.ConnectionRunning)
		soon(t, func() bool {
			st := b.node.Status().KillSwitch
			return !st.Enforced && st.Error == domain.KillSwitchApplyFailed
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
		b := startDevice(t, s, reg, true, withKillSwitch(host, func(c *Config) { c.Defaults.KillSwitch = new(true) }),
			deviceOpt{prepare: func(_ *Config, p *Platform) { p.KillSwitchReapply = 200 * time.Millisecond }})
		b.tunnel(t, domain.ConnectionRunning)
		soon(t, func() bool {
			st := b.node.Status().KillSwitch
			return st.Active && !st.Enforced && st.Error == domain.KillSwitchApplyFailed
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
			opts := []deviceOpt{withKillSwitch(host, func(c *Config) { c.Defaults.KillSwitch = new(true) })}
			if removed {
				opts = append(opts, deviceOpt{prepare: func(c *Config, _ *Platform) {
					writeFile(t, c.MapPath(), s.buildWithout(t, 1, s.b), 0o600)
				}})
			}
			b := startDevice(t, s, reg, false, opts...)
			soon(t, func() bool {
				st := b.node.Status()
				return st.Removed == removed && st.KillSwitch.Active && st.KillSwitch.Error == domain.KillSwitchApplyFailed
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
		b.tunnel(t, domain.ConnectionStopped)

		notEnforced := func(err error, want domain.KillSwitchError) bool {
			var ne *domain.KillSwitchNotEnforcedError
			return errors.As(err, &ne) && ne.Reason == want
		}
		host.failWith(errors.New("nftables says no"))
		if err := b.node.SetKillSwitch(ctx, true); !notEnforced(err, domain.KillSwitchApplyFailed) {
			t.Fatalf("on while applying fails: %v, want %s", err, domain.KillSwitchApplyFailed)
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
		if err := b.node.SetKillSwitch(ctx, false); !notEnforced(err, domain.KillSwitchRemoveFailed) {
			t.Fatalf("off while removing fails: %v, want %s", err, domain.KillSwitchRemoveFailed)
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
		if err := b.node.SetKillSwitch(ctx, true); !errors.Is(err, domain.ErrNotRunning) {
			t.Fatalf("on with the node stopped: %v, want ErrNotRunning", err)
		}
		if p := domain.Settle(storedChoices(t, b.node.cfg), domain.Choices{}, domain.Choices{}); !p.KillSwitch {
			t.Errorf("the stopped node's toggle isn't stored: %v", p)
		}
	})
}

// A device that already took its machine's network keeps enforcing its kill switch on a
// map that asks it to serve, whether it ran before or waited without a section, and
// follows the toggle: only one started on such a map leaves the machine alone, until
// another map comes.
func TestTheKillSwitchOnAMapThatAsksADeviceToServe(t *testing.T) {
	for name, tc := range map[string]struct {
		first func(*testing.T, *testSpace) []byte
		left  bool
	}{
		"ran before":        {first: func(t *testing.T, s *testSpace) []byte { return s.build(t, 1) }},
		"waited without it": {first: func(t *testing.T, s *testSpace) []byte { return s.buildWithout(t, 1, s.b) }},
		"started on it":     {first: func(t *testing.T, s *testSpace) []byte { return s.buildBoth(t, 1, bRelays) }, left: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newTestSpace(t)
				_, reg := memoryRegistry(t)
				startNode(t, reg, s.a, s.verified(t, 1))
				host := &memKillSwitches{}
				host.put(&firewall.KillSwitchRules{TUN: "thinkpol0", Mark: routetable.Mark}) // a crashed run's
				b := startDevice(t, s, reg, false, withKillSwitch(host, nil), deviceOpt{prepare: func(c *Config, _ *Platform) {
					writeFile(t, c.MapPath(), tc.first(t, s), 0o600)
				}})
				b.maps <- s.buildBoth(t, 2, bRelays)
				soon(t, func() bool { st := b.node.Status(); return st.MapVersion == 2 && st.IsolationMismatch })
				for _, on := range []bool{true, false, true} {
					err := b.node.SetKillSwitch(t.Context(), on)
					st, r := b.node.Status().KillSwitch, host.rules()
					if tc.left {
						var ne *domain.KillSwitchNotEnforcedError
						if !errors.As(err, &ne) || ne.Reason != domain.KillSwitchNotApplied || st.On != on || st.Enforced || st.Error != domain.KillSwitchNotApplied || r == nil || r.TUN == "" {
							t.Fatalf("on %v: %v, status %+v, on the host %+v; want the crashed run's left", on, err, st, r)
						}
						continue
					}
					if err != nil || st.On != on || !st.Enforced || (r != nil) != on || r != nil && (r.TUN != "" || !r.Allow.IsEmpty()) {
						t.Fatalf("on %v: %v, status %+v, on the host %+v; want it followed", on, err, st, r)
					}
				}

				b.maps <- s.buildWithout(t, 3, s.b)
				soon(t, func() bool { return b.node.Status().Removed })
				if st, r := b.node.Status().KillSwitch, host.rules(); !st.On || !st.Enforced || r == nil || r.TUN != "" || !r.Allow.IsEmpty() {
					t.Fatalf("removed: status %+v, on the host %+v", st, r)
				}
				b.maps <- s.build(t, 4)
				soon(t, func() bool { return b.node.Status().MapVersion == 4 })
				if r := inPlace(t, host, "down"); !r.Allow.Contains(s.listen.Addr()) {
					t.Fatalf("back on its map it lets out %v", r.Allow.Prefixes())
				}
			})
		})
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
		b.tunnel(t, domain.ConnectionRunning)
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
		if err := <-disconnected; !errors.Is(err, domain.ErrNotRunning) {
			t.Errorf("Disconnect: %v, want ErrNotRunning", err)
		}
		inPlace(t, host, "down") // the crash posture holds while the agent is down

		next := startDevice(t, s, reg, true, withKillSwitch(host, nil), withSplitTunnel(rules.SplitTunnelOff), deviceOpt{prepare: service})
		next.tunnel(t, domain.ConnectionStopped)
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
		b.tunnel(t, domain.ConnectionRunning)
		if c, _, _ := rec.Load(); !c {
			t.Error("the record says disconnected with the node connected")
		}
		inPlace(t, host, "up")
	})
}

// Before the node runs, the kill switch is reported not applied yet, not
// enforced: nothing has been put as meant; the health leaves that to the
// start.
func TestAKillSwitchNotAppliedYetIsSaidSo(t *testing.T) {
	s := newTestSpace(t)
	plat := testPlatform()
	plat.NewKillSwitch = (&memKillSwitches{}).new
	cfg := testConfig(s.nodeDir(t, s.b, 1))
	cfg.Defaults.KillSwitch = new(true)
	n, err := Prepare(cfg, Logs{}, plat)
	if err != nil {
		t.Fatal(err)
	}
	st := n.Status()
	if k := st.KillSwitch; k.Enforced || k.Error != domain.KillSwitchNotApplied || !k.On {
		t.Errorf("kill switch before the start: %+v, want on, not applied", k)
	}
	if slices.Contains(st.Health().Problems, ProblemKillSwitch) {
		t.Errorf("health %+v counts a kill switch not applied yet as failed", st.Health())
	}
}
