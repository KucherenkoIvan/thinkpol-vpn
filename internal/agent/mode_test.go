package agent

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
)

// withExit gives device b a way out to the internet, through a.
func (s *testSpace) withExit() {
	s.deviceChains, s.serverEgress = []netmap.Chain{{Name: "nl", ExitNode: s.a.ID}}, true
	s.devicePresets = netmap.RulePresets{Chain: "nl"}
}

// breakHost keeps what the kill switch held each time the routes went away or
// came back, which is while the host has none, and each time a test has it look.
type breakHost struct {
	memKillSwitches
	seenMu sync.Mutex
	seen   []*firewall.KillSwitchRules
	last   routetable.Want
}

func (h *breakHost) see() {
	h.seenMu.Lock()
	defer h.seenMu.Unlock()
	h.seen = append(h.seen, h.rules())
}

// taken is what was seen since the last call.
func (h *breakHost) taken() []*firewall.KillSwitchRules {
	h.seenMu.Lock()
	defer h.seenMu.Unlock()
	seen := h.seen
	h.seen = nil
	return seen
}

func (h *breakHost) want() routetable.Want {
	h.seenMu.Lock()
	defer h.seenMu.Unlock()
	return h.last
}

func (h *breakHost) opt(set func(*Config)) deviceOpt {
	o := withKillSwitch(&h.memKillSwitches, set)
	prepare := o.prepare
	o.prepare = func(c *Config, p *Platform) {
		prepare(c, p)
		p.NewRouteTable = func(*slog.Logger, routetable.Guard) (RouteEnforcer, error) { return &breakTable{host: h}, nil }
	}
	return o
}

type breakTable struct {
	wantsTable
	host *breakHost
	up   bool
}

func (b *breakTable) Enforce(ctx context.Context, w routetable.Want) error {
	if !b.up {
		b.host.see()
	}
	b.up = true
	b.host.seenMu.Lock()
	b.host.last = w
	b.host.seenMu.Unlock()
	return b.wantsTable.Enforce(ctx, w)
}

func (b *breakTable) Close() error {
	b.host.see()
	return b.wantsTable.Close()
}

// Tunnel to LAN and back on a connected device: the routes follow, the overlay works
// on, and it stays a connected device. Whatever the kill switch's toggle, nothing but the links leaves while the routes are away.
func TestAConnectedDeviceChangesItsMode(t *testing.T) {
	for name, tc := range map[string]struct {
		on     bool
		local  bool // the local network allowed
		split  rules.SplitTunnel
		space  []netmap.Rule // in place of the presets, for the way out
		tunnel string        // the kill switch in place in mode tunnel
	}{
		"kill switch on":  {on: true, tunnel: "connected"},
		"local network":   {on: true, local: true, tunnel: "connected"},
		"kill switch off": {tunnel: "none"},
		"crash posture":   {split: rules.SplitTunnelOff, tunnel: "connected"},
		"no presets":      {space: []netmap.Rule{{Match: netmap.Match{Kind: netmap.MatchDefault}, Action: netmap.ToChain("nl")}}, tunnel: "none"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newTestSpace(t)
				s.withExit()
				if tc.space != nil {
					s.deviceRules, s.devicePresets = tc.space, netmap.RulePresets{}
				}
				_, reg := memoryRegistry(t)
				startNode(t, reg, s.a, s.verified(t, 1))
				host := &breakHost{}
				b := startDevice(t, s, reg, true, host.opt(nil), withSplitTunnel(tc.split), deviceOpt{
					prepare: func(_ *Config, p *Platform) {
						p.Subnets = func() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")} }
					},
					node:   func(n *Node) { n.preferences.KillSwitch, n.preferences.AllowLocalNetwork = &tc.on, &tc.local },
					tuning: func(tu *tuning) { tu.tableFault = func() error { host.see(); return nil } },
				})
				b.tunnel(t, ConnectionRunning)
				inPlace(t, &host.memKillSwitches, tc.tunnel)
				host.taken()
				a4, _ := overlay(1)
				b4, _ := overlay(2)
				for _, mode := range []routetable.Mode{routetable.ModeLAN, routetable.ModeTunnel} {
					if err := b.node.SetMode(t.Context(), mode); err != nil {
						t.Fatal(err)
					}
					st := b.node.Status()
					if st.Connection != ConnectionRunning || st.Mode != mode || st.KillSwitch.On != tc.on || !st.KillSwitch.Enforced {
						t.Errorf("%s: status %+v", mode, st)
					}
					all := mode == routetable.ModeTunnel
					if got := host.want().Mode == routetable.ModeLAN; got == all {
						t.Errorf("%s: the routes are the overlay's alone: %v", mode, got)
					}
					if b.node.routesAll() != all {
						t.Errorf("%s: the TUN takes everything: %v", mode, !all)
					}
					left := "none"
					if all {
						left = tc.tunnel
					}
					inPlace(t, &host.memKillSwitches, left)
					seen := host.taken()
					if len(seen) < 2 {
						t.Fatalf("%s: the routes went and came %d times", mode, len(seen))
					}
					for _, r := range seen {
						if r == nil || r.TUN != "" || !r.Allow.Contains(s.listen.Addr()) || !tc.local && len(r.Allow.Ranges()) != 1 {
							t.Errorf("%s: with the routes away the kill switch holds %+v, want the link's entry let out alone", mode, r)
						}
					}
					b.ping(t, b4, a4)
				}
			})
		})
	}
}

// A start that fails in the change is told, and tried again in the mode chosen,
// with the kill switch holding till then.
func TestAStartThatFailsInAChangeOfScopeIsRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		s.withExit()
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		host := &breakHost{}
		b := startDevice(t, s, reg, true, host.opt(func(c *Config) { c.Defaults.Mode = routetable.ModeLAN }),
			deviceOpt{node: func(n *Node) { n.preferences.KillSwitch = proto.Bool(true) }})
		b.tunnel(t, ConnectionRunning)
		b.failTUN <- struct{}{}
		var se *StartError
		if err := b.node.SetMode(t.Context(), routetable.ModeTunnel); !errors.As(err, &se) || se.Step != StepTUN {
			t.Fatalf("got %v, want a StartError at %s", err, StepTUN)
		}
		if st := b.node.Status(); st.Connection != ConnectionRetrying || st.Mode != routetable.ModeTunnel || !st.KillSwitch.Active {
			t.Errorf("after the failure: %+v", st)
		}
		if r := host.rules(); r == nil || r.TUN != "" {
			t.Errorf("after the failure the kill switch holds %+v", r)
		}
		b.tunnel(t, ConnectionRunning)
		inPlace(t, &host.memKillSwitches, "connected")
		if host.want().Mode == routetable.ModeLAN {
			t.Error("back with the overlay's routes alone")
		}
	})
}

// Down, a device takes the mode at its next start, in this run or another.
func TestAModeChosenWhileDownIsTheNextStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		s.withExit()
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		host := &breakHost{}
		b := startDevice(t, s, reg, false, host.opt(nil))
		b.tunnel(t, ConnectionStopped)
		if err := b.node.SetMode(t.Context(), routetable.ModeLAN); err != nil {
			t.Fatal(err)
		}
		if st := b.node.Status(); st.Connection != ConnectionStopped || st.Mode != routetable.ModeLAN || b.tuns.Load() != 0 || host.count() != 0 {
			t.Errorf("chosen while disconnected: %+v, %d TUNs, %d kill switches", st, b.tuns.Load(), host.count())
		}
		if err := b.node.Connect(t.Context()); err != nil {
			t.Fatal(err)
		}
		if host.want().Mode != routetable.ModeLAN {
			t.Error("connected with all the routes")
		}
		n, err := Prepare(b.node.cfg, Logs{}, testPlatform())
		if err != nil {
			t.Fatal(err)
		}
		if n.settings().Mode != routetable.ModeLAN || n.Status().Mode != routetable.ModeLAN {
			t.Errorf("after a restart: %+v", n.Status())
		}

		// Removed from the space it waits, and comes back with the last one chosen.
		b.maps <- s.buildWithout(t, 2, s.b)
		b.tunnel(t, ConnectionRemoved)
		if err := b.node.SetMode(t.Context(), routetable.ModeTunnel); err != nil {
			t.Fatal(err)
		}
		b.maps <- s.build(t, 3)
		b.tunnel(t, ConnectionRunning)
		if host.want().Mode == routetable.ModeLAN {
			t.Error("back in the space with the overlay's routes alone")
		}
	})
}

// Everything can't go to a space with no way out for this device: nothing changes.
func TestEverythingNeedsAWayOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // a call that waits for the node ends as a deadlock
		s := newTestSpace(t)
		cfg := testConfig(s.nodeDir(t, s.b, 1))
		cfg.Defaults.Mode = routetable.ModeLAN
		n, err := Prepare(cfg, Logs{}, testPlatform())
		if err != nil {
			t.Fatal(err)
		}
		if err := n.SetMode(t.Context(), routetable.ModeTunnel); !errors.Is(err, ErrNoExit) {
			t.Errorf("got %v, want ErrNoExit", err)
		}
		if n.settings().Mode != routetable.ModeLAN {
			t.Error("the refused mode is chosen")
		}
		a, err := Prepare(serverConfig(s.nodeDir(t, s.a, 1)), Logs{}, testPlatform())
		if err != nil {
			t.Fatal(err)
		}
		if err := a.SetMode(t.Context(), routetable.ModeLAN); !errors.Is(err, ErrClosedOff) {
			t.Errorf("a server: %v", err)
		}
		if err := a.SetAddressRules(t.Context(), nil); !errors.Is(err, ErrClosedOff) {
			t.Errorf("a server's address rules: %v", err)
		}
	})
}

func addressRule(prefix string, a netmap.Action) netmap.Rule {
	return netmap.Rule{Match: netmap.Match{Kind: netmap.MatchCIDR, Prefix: netip.MustParsePrefix(prefix)}, Action: a}
}

// The member's rules take effect at once, the first that matches, over the split
// tunnel and in place of config.json's, and stay after a restart; an empty list
// is a choice too.
func TestAMemberSendsAddressesTheirOwnWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		s.withExit()
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		host := &breakHost{}
		b := startDevice(t, s, reg, true, host.opt(func(c *Config) {
			c.Defaults.Rules.Rules = []netmap.Rule{addressRule("198.51.100.0/24", netmap.Direct)}
		}), withSplitTunnel(rules.SplitTunnelOff))
		b.tunnel(t, ConnectionRunning)
		direct := func(address string) bool { return host.want().Direct.Contains(netip.MustParseAddr(address)) }
		if !direct("198.51.100.7") || direct("192.0.2.7") {
			t.Error("config.json's rules don't hold before the member has any")
		}
		if got := b.node.Status().AddressRules; len(got) != 0 {
			t.Errorf("the status has the owner's rules as the member's: %v", got)
		}
		own := []netmap.Rule{addressRule("192.0.2.64/26", rules.ToExit), addressRule("192.0.2.128/26", netmap.Block), addressRule("192.0.2.0/24", netmap.Direct)}
		if err := b.node.SetAddressRules(t.Context(), own); err != nil {
			t.Fatal(err)
		}
		for address, want := range map[string]bool{"192.0.2.7": true, "192.0.2.65": false, "192.0.2.129": false, "198.51.100.7": false} {
			if got := direct(address); got != want {
				t.Errorf("%s goes around the tunnel: %v, want %v", address, got, want)
			}
		}
		if got := b.node.Status().AddressRules; !slices.Equal(got, own) {
			t.Errorf("status %v, want %v", got, own)
		}
		n, err := Prepare(b.node.cfg, Logs{}, testPlatform())
		if err != nil {
			t.Fatal(err)
		}
		if got := n.settings().Rules.Rules; !slices.Equal(got, own) || !slices.Equal(n.Status().AddressRules, own) {
			t.Errorf("after a restart: %v", got)
		}
		if err := b.node.SetAddressRules(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if direct("192.0.2.7") || direct("198.51.100.7") {
			t.Error("a rule left after the last was removed")
		}
	})
}

// A newer binary's choices, read by this one, let nothing out.
func TestChoicesOfANewerBinaryLetNothingOut(t *testing.T) {
	got := DeviceSettings{Mode: routetable.ModeLAN}.with(&preferencesv1.Preferences{
		Mode: preferencesv1.RouteScope(99).Enum(),
		AddressRules: &preferencesv1.AddressRules{Rules: []*preferencesv1.AddressRule{
			{Prefix: "192.0.2.0/24", Action: preferencesv1.AddressAction(99)}}},
	})
	if got.Mode != routetable.ModeTunnel || !slices.Equal(got.Rules.Rules, []netmap.Rule{addressRule("192.0.2.0/24", netmap.Block)}) {
		t.Errorf("%+v", got)
	}
}
