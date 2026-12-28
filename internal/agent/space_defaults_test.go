package agent

import (
	"errors"
	"fmt"
	"maps"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// buildDefaults signs a map at version that has defaults for b.
func (s *testSpace) buildDefaults(t *testing.T, version uint64, d netmap.Defaults) []byte {
	t.Helper()
	return s.buildEditing(t, version, s.b, func(b *netmap.Section) { b.Node.Defaults = d })
}

func startsOn(t *testing.T, envelope []byte) deviceOpt {
	return deviceOpt{prepare: func(c *Config, _ *Platform) { writeFile(t, c.MapPath(), envelope, 0o600) }}
}

func (d *deviceNode) onMap(t *testing.T, version uint64) Status {
	t.Helper()
	var st Status
	soon(t, func() bool { st = d.node.Status(); return st.MapVersion == version })
	return st
}

// The space's kill switch is in place from the map that turns it on to the one that takes
// it back, whatever comes in between, and is nobody's stored choice.
func TestTheSpacesKillSwitchHoldsUntilAMapTakesItBack(t *testing.T) {
	on := netmap.Defaults{KillSwitch: new(true)}
	for _, connect := range []bool{false, true} {
		t.Run(fmt.Sprintf("connected %v", connect), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newTestSpace(t)
				s.withExit()
				_, reg := memoryRegistry(t)
				startNode(t, reg, s.a, s.verified(t, 1))
				host, shape := &memKillSwitches{}, "down"
				b := startDevice(t, s, reg, connect, withKillSwitch(host, func(c *Config) { c.FailClosedAfterCrash = false }))
				if connect {
					shape = "connected"
					b.tunnel(t, domain.ConnectionRunning)
				}
				if host.rules() != nil {
					t.Fatal("in place with nobody's word for it")
				}

				b.maps <- s.buildDefaults(t, 2, on)
				inPlace(t, host, shape)
				if st := b.node.Status(); !st.KillSwitch.On || !st.KillSwitch.Enforced || st.Sources["kill_switch"] != domain.FromSpace {
					t.Errorf("status %+v, from %s", st.KillSwitch, st.Sources["kill_switch"])
				}
				if err := b.node.SetMode(t.Context(), domain.ModeLAN); err != nil {
					t.Fatal(err)
				}
				inPlace(t, host, "none")
				if err := b.node.SetMode(t.Context(), domain.ModeTunnel); err != nil {
					t.Fatal(err)
				}
				inPlace(t, host, shape)

				removed := host.removed()
				b.maps <- s.buildDefaults(t, 3, on)
				b.onMap(t, 3)
				b.maps <- s.buildWithout(t, 4, s.b)
				b.onMap(t, 4)
				inPlace(t, host, "down")
				b.maps <- s.buildDefaults(t, 5, on)
				b.onMap(t, 5)
				inPlace(t, host, shape)
				b.maps <- s.buildEditing(t, 6, s.b, func(b *netmap.Section) { // what a device doesn't do, so without a member's defaults
					bRelays(nil, b)
					b.Rules, b.Chains, b.Presets = nil, nil, netmap.RulePresets{}
				})
				b.onMap(t, 6)
				inPlace(t, host, "down")
				b.maps <- s.buildDefaults(t, 7, on)
				b.onMap(t, 7)
				inPlace(t, host, shape)
				if n := host.removed() - removed; n != 0 {
					t.Errorf("it was taken away %d times on the way", n)
				}
				if stored := storedChoices(t, b.node.cfg).KillSwitch; stored != nil {
					t.Errorf("stored as the member's own: %v", *stored)
				}

				b.maps <- s.build(t, 8)
				inPlace(t, host, "none")
				if st := b.node.Status(); st.KillSwitch.On || st.Sources["kill_switch"] != domain.BuiltIn {
					t.Errorf("taken back: status %+v, from %s", st.KillSwitch, st.Sources["kill_switch"])
				}
			})
		})
	}
}

// The "off" of the member, or of config.json, stands against the space's "on", over a start
// too, and the space's stands from the start where nobody has said.
func TestTheSpacesKillSwitchGoesOverNobodysWord(t *testing.T) {
	const down = "down"
	for name, tc := range map[string]struct {
		member, config *bool
		want           string
		from           domain.Source
	}{
		"nobody":                 {nil, nil, down, domain.FromSpace},
		"the member":             {new(false), nil, "none", domain.FromMember},
		"config.json":            {nil, new(false), "none", domain.FromConfig},
		"the member over a file": {new(true), new(false), down, domain.FromMember},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newTestSpace(t)
				_, reg := memoryRegistry(t)
				host := &memKillSwitches{}
				b := startDevice(t, s, reg, false, startsOn(t, s.buildDefaults(t, 1, netmap.Defaults{KillSwitch: new(true)})),
					withKillSwitch(host, func(c *Config) {
						c.Defaults.KillSwitch = tc.config
						if tc.member != nil {
							choose(t, *c, domain.Choices{KillSwitch: tc.member})
						}
					}))
				for version := uint64(1); version <= 2; version++ {
					soon(t, func() bool { return b.node.Status().KillSwitch.Enforced })
					inPlace(t, host, tc.want)
					if st := b.onMap(t, version); st.Sources["kill_switch"] != tc.from {
						t.Errorf("map %d: from %s, want %s", version, st.Sources["kill_switch"], tc.from)
					}
					if version == 1 {
						b.maps <- s.buildDefaults(t, 2, netmap.Defaults{KillSwitch: new(true)})
					}
				}
			})
		})
	}
}

// Every other default a map brings or takes back is what the device runs with from then on,
// and at its next start.
func TestADeviceFollowsTheSpacesDefaults(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, true)
		b.tunnel(t, domain.ConnectionRunning)
		timing := map[string]netmap.LinkTiming{memory.Name: {WakeupLimit: new(8 * time.Second), IdleCheck: &netmap.IdleCheck{Min: time.Minute, Max: time.Minute}}}
		d := netmap.Defaults{AllowLocalNetwork: new(true), ConnectOnBoot: new(true), SplitTunnel: netmap.SplitTunnelOff, RedialInterval: new(time.Second), SuspendIdleLinks: new(true), Links: timing}
		b.maps <- s.buildDefaults(t, 2, d)
		soon(t, func() bool { st := b.node.Status(); return st.SplitTunnel == "off" && st.RulesEnforced })
		st := b.onMap(t, 2)
		if !st.ConnectOnBoot || !st.KillSwitch.AllowLocalNetwork {
			t.Errorf("status %+v", st)
		}
		for _, key := range []string{"connect_on_boot", "allow_local_network", "split_tunnel", "link_redial_interval_ms", "suspend_idle_links", "transports.memory.wakeup_limit_seconds", "transports.memory.idle_check"} {
			if st.Sources[key] != domain.FromSpace {
				t.Errorf("%s is from %q", key, st.Sources[key])
			}
		}
		b.maps <- s.build(t, 3)
		soon(t, func() bool { st := b.node.Status(); return st.SplitTunnel == "space" && st.RulesEnforced })
		builtIn := domain.Settle(domain.Choices{}, domain.Choices{}, domain.Choices{}).Sources
		delete(builtIn, "apps") // a phone's alone
		if st := b.onMap(t, 3); st.ConnectOnBoot || st.KillSwitch.AllowLocalNetwork || !maps.Equal(st.Sources, builtIn) {
			t.Errorf("taken back: status %+v", st)
		}
	})
}

// A device that rests has no link and nothing wrong with it, also after it connected anew,
// and is at work again with what it sends.
func TestADeviceRests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		a := startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, true)
		b.tunnel(t, domain.ConnectionRunning)
		b.maps <- s.buildDefaults(t, 2, netmap.Defaults{SuspendIdleLinks: new(true)})
		b.applied(t, 2)
		ctx := t.Context()
		reaches := func() {
			t.Helper()
			from, _ := overlay(2)
			to, _ := overlay(1)
			b.ping(t, from, to)
		}
		reaches()
		if err := b.node.Rest(ctx, true); err != nil {
			t.Fatal(err)
		}
		rests := func() {
			t.Helper()
			st := b.node.Status()
			if n := neighborsOf(st); len(n) != 1 || n[0].State != path.Suspended || st.Health().Level != HealthOK || st.Reach().Up != 1 {
				t.Fatalf("neighbors %+v, health %+v, reach %+v", n, st.Health(), st.Reach())
			}
		}
		rests()
		if n := neighborsOf(a.status()); len(n) != 1 || n[0].State != path.Suspended {
			t.Fatalf("the far end sees %+v", n)
		}
		if err := b.node.Refresh(ctx); err != nil || neighborsOf(b.node.Status())[0].State != path.Up {
			t.Fatalf("a refresh doesn't wake the link: %v", err)
		}
		reaches()

		if err := errors.Join(b.node.Disconnect(ctx), b.node.Refresh(ctx), b.node.Rest(ctx, true), b.node.Connect(ctx)); err != nil {
			t.Fatal(err)
		}
		bubble.Pass(time.Minute)
		rests()
		if err := b.node.Rest(ctx, false); err != nil {
			t.Fatal(err)
		}
		reaches()
		bubble.Pass(time.Minute)
		if n := neighborsOf(b.node.Status()); n[0].State != path.Up {
			t.Fatal("awake, the link was suspended within a minute")
		}

		since := neighborsOf(b.node.Status())[0].UpSince
		if err := b.node.Moved(ctx, true); err != nil {
			t.Fatal(err)
		}
		soon(t, func() bool {
			n := neighborsOf(b.node.Status())
			return n[0].State == path.Up && n[0].UpSince.After(since)
		})
		if err := b.node.Moved(ctx, false); err != nil {
			t.Fatal(err)
		}
		soon(t, func() bool { return neighborsOf(b.node.Status())[0].State != path.Up })
	})
}
