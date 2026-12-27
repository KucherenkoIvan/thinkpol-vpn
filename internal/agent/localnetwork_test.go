package agent

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func prefixList(ps ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ps))
	for i, p := range ps {
		out[i] = netip.MustParsePrefix(p)
	}
	return out
}

// A host is on the networks of its interfaces that are up with a carrier, not
// on a tunnel's.
func TestTheSubnetsOfAnInterface(t *testing.T) {
	addrs := []net.Addr{
		&net.IPNet{IP: net.IPv4(192, 168, 1, 20), Mask: net.CIDRMask(24, 32)},
		&net.IPNet{IP: net.ParseIP("fd00:1::20"), Mask: net.CIDRMask(64, 128)},
	}
	const on = net.FlagUp | net.FlagRunning | net.FlagBroadcast
	for _, c := range []struct {
		name  string
		flags net.Flags
		want  []netip.Prefix
	}{
		{"Wi-Fi", on, prefixList("192.168.1.0/24", "fd00:1::/64")},
		{"no carrier", net.FlagUp | net.FlagBroadcast, nil},
		{"down", net.FlagBroadcast, nil},
		{"a tunnel", net.FlagUp | net.FlagRunning | net.FlagPointToPoint, nil},
		{"loopback", net.FlagUp | net.FlagRunning | net.FlagLoopback, nil},
	} {
		if got := subnetsOf(c.flags, addrs); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// lanHost is a host whose network the test changes; it tells what each layout
// sends direct and each Apply lets out.
type lanHost struct {
	noRouteTable
	subnets atomic.Pointer[[]netip.Prefix]
	changed chan struct{}
	direct  chan *lists.Set
	allow   chan firewall.KillSwitchRules
}

func newLANHost(subnets ...string) *lanHost {
	h := &lanHost{changed: make(chan struct{}), direct: make(chan *lists.Set, 100), allow: make(chan firewall.KillSwitchRules, 100)}
	h.on(subnets...)
	return h
}

func (h *lanHost) on(subnets ...string) {
	ps := prefixList(subnets...)
	h.subnets.Store(&ps)
}

func (h *lanHost) opt() deviceOpt {
	return deviceOpt{prepare: func(_ *Config, p *Platform) {
		p.Subnets = func() []netip.Prefix { return *h.subnets.Load() }
		p.NewRouteTable = func(*slog.Logger, routetable.Guard) (RouteEnforcer, error) { return h, nil }
		p.NewKillSwitch = func() KillSwitch { return lanKillSwitch{h} }
	}}
}

func (h *lanHost) Enforce(_ context.Context, w routetable.Want) error {
	h.direct <- w.Direct
	return nil
}

func (h *lanHost) Changed() <-chan struct{} { return h.changed }

type lanKillSwitch struct{ h *lanHost }

func (k lanKillSwitch) Apply(_ context.Context, r firewall.KillSwitchRules) error {
	k.h.allow <- r
	return nil
}

func (k lanKillSwitch) Close() error { return nil }

// receives waits for a value that is as wanted, less than the period in which
// the agent looks at the network without being told.
func receives[T any](t *testing.T, what string, ch <-chan T, ok func(T) bool) {
	t.Helper()
	var last T
	for deadline := time.After(killSwitchReapply / 2); ; {
		select {
		case last = <-ch:
			if ok(last) {
				return
			}
		case <-deadline:
			t.Fatalf("%s: last %+v", what, last)
		}
	}
}

// lets waits until exactly the subnets go direct and the kill switch lets
// them, the entry and what stays on the local network out.
func (h *lanHost) lets(t *testing.T, what string, entry netip.Addr, subnets ...string) {
	t.Helper()
	receives(t, what+": direct", h.direct, func(s *lists.Set) bool { return s.Equal(mustSet(t, subnets...)) })
	allow := append(slices.Clone(subnets), netip.PrefixFrom(entry, entry.BitLen()).String())
	for _, p := range firewall.LocalNetworkScoped {
		allow = append(allow, p.String())
	}
	receives(t, what+": the kill switch", h.allow, func(r firewall.KillSwitchRules) bool { return r.Allow.Equal(mustSet(t, allow...)) })
}

// With the local network allowed the private subnets the device is on, and no others, go
// direct and pass the kill switch, and both follow it to another network.
// What overlaps the space's own network stays in the tunnel.
func TestAllowLocalNetworkFollowsTheDevicesNetwork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		s.deviceRules = []netmap.Rule{{Match: netmap.Match{Kind: netmap.MatchDefault}, Action: netmap.Block}}
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		ctx := context.Background()
		h := newLANHost("192.168.1.0/24", "fe80::/64", "203.0.113.0/24", "100.64.7.0/24", "fd00:1:2:3::/64", "10.0.0.7/32", "8.0.0.0/5")
		b := startDevice(t, s, reg, true, h.opt())
		b.tunnel(t, ConnectionRunning)
		receives(t, "local network off", h.direct, (*lists.Set).IsEmpty)
		if err := b.node.SetKillSwitch(ctx, true); err != nil {
			t.Fatal(err)
		}
		receives(t, "local network off: the kill switch", h.allow, func(r firewall.KillSwitchRules) bool { return len(r.Allow.Ranges()) == 1 })

		if err := b.node.SetAllowLocalNetwork(ctx, true); err != nil {
			t.Fatal(err)
		}
		h.lets(t, "at home", s.listen.Addr(), "192.168.1.0/24")
		if got := b.node.Status().KillSwitch.LocalNetwork; !slices.Equal(got, prefixList("192.168.1.0/24")) {
			t.Errorf("status %v", got)
		}

		h.on("10.0.0.0/8", "fd00:9::/64")
		h.changed <- struct{}{}
		h.lets(t, "on another network", s.listen.Addr(), "10.0.0.0/8", "fd00:9::/64")

		// Another split tunnel keeps it, and the space's again.
		for _, p := range []rules.SplitTunnel{rules.SplitTunnelOff, rules.SplitTunnelSpace} {
			_ = b.node.SetSplitTunnel(ctx, p.String()) // the test space can't build "off", which then blocks all but local
		}
		receives(t, "the space's rules again", h.direct, func(s *lists.Set) bool { return s.Equal(mustSet(t, "10.0.0.0/8", "fd00:9::/64")) })

		// Down, the kill switch follows too, and refuses the local network's DNS.
		if err := b.node.Disconnect(ctx); err != nil {
			t.Fatal(err)
		}
		h.on("172.16.5.0/24")
		if err := b.node.SetKillSwitch(ctx, true); err != nil {
			t.Fatal(err)
		}
		receives(t, "disconnected, on a third network", h.allow, func(r firewall.KillSwitchRules) bool {
			return r.Allow.Contains(netip.MustParseAddr("172.16.5.1")) && !r.Allow.Contains(netip.MustParseAddr("10.0.0.1")) &&
				r.NoDNS.Contains(netip.MustParseAddr("172.16.5.1"))
		})
		if err := b.node.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		receives(t, "connected there", h.direct, func(s *lists.Set) bool { return s.Equal(mustSet(t, "172.16.5.0/24")) })

		if err := b.node.SetAllowLocalNetwork(ctx, false); err != nil {
			t.Fatal(err)
		}
		receives(t, "off again", h.direct, (*lists.Set).IsEmpty)
		if got := b.node.Status().KillSwitch.LocalNetwork; got != nil {
			t.Errorf("status %v with the local network allowed off", got)
		}
	})
}
