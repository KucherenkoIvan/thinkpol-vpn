package host

import (
	"errors"
	"log/slog"
	"net/netip"
	"reflect"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// ownFirewall is the machine's own firewall: rule is who thinkpol has it let in.
type ownFirewall struct {
	rule    *firewall.MayEnter
	changes int
	refuses bool
}

func (f *ownFirewall) letIn(e *firewall.MayEnter) error {
	if f.refuses {
		return errors.New("its service is stopped")
	}
	f.changes++
	f.rule = nil
	if e != nil {
		f.rule = new(*e)
	}
	return nil
}

func inSpace(lan bool, networks ...string) netmap.Section {
	s := netmap.Section{Node: netmap.NodeSettings{Switches: netmap.Switches{LAN: lan}, IPv4Network: netip.MustParsePrefix(networks[0])}}
	if len(networks) > 1 {
		s.Node.IPv6Network = netip.MustParsePrefix(networks[1])
	}
	return s
}

func letInNetwork(f *ownFirewall, retry time.Duration) *Network {
	n := NewNetwork(NetworkOptions{Log: slog.New(slog.DiscardHandler), RetryAfter: retry, Device: &Device{LetIn: f.letIn}})
	n.Begin(domain.ModeLAN)
	n.tun = "thinkpol"
	return n
}

// The LAN switch opens every program, and without it the space's maps are still handed out;
// both to the space's own addresses alone, on the tunnel alone.
func TestWhoTheMachinesFirewallLetsIn(t *testing.T) {
	v4, v6 := netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd12:3456:789a::/48")
	for name, c := range map[string]struct {
		section netmap.Section
		want    firewall.MayEnter
	}{
		"LAN on":             {inSpace(true, v4.String(), v6.String()), firewall.MayEnter{TUN: "thinkpol", From: []netip.Prefix{v4, v6}}},
		"LAN off":            {inSpace(false, v4.String(), v6.String()), firewall.MayEnter{TUN: "thinkpol", From: []netip.Prefix{v4, v6}, Port: 4717}},
		"no IPv6 of a space": {inSpace(false, v4.String()), firewall.MayEnter{TUN: "thinkpol", From: []netip.Prefix{v4}, Port: 4717}},
	} {
		f := &ownFirewall{}
		letInNetwork(f, time.Second).PointSystem(c.section, true)
		if f.rule == nil || !reflect.DeepEqual(*f.rule, c.want) {
			t.Errorf("%s: lets in %+v, want %+v", name, f.rule, c.want)
		}
	}
}

// Replacing the rule may cut open connections, so only what changes who may enter does.
func TestTheRuleFollowsTheMapAndGoesWithTheConnection(t *testing.T) {
	f := &ownFirewall{}
	n := letInNetwork(f, time.Second)
	n.PointSystem(inSpace(true, "100.64.0.0/10"), false)
	n.PointSystem(inSpace(true, "100.64.0.0/10"), false)
	if f.changes != 1 {
		t.Errorf("the same map changed the rule %d times", f.changes)
	}
	n.PointSystem(inSpace(true, "10.9.0.0/16"), false)
	if got := f.rule.From; len(got) != 1 || got[0] != netip.MustParsePrefix("10.9.0.0/16") {
		t.Errorf("the space's addresses changed, and it lets in %v", got)
	}
	n.PointSystem(inSpace(false, "10.9.0.0/16"), false)
	if f.rule.Port == 0 {
		t.Error("LAN was turned off, and every program is still reachable")
	}
	n.RestoreSystem()
	if f.rule != nil {
		t.Errorf("disconnected, and it lets in %+v", f.rule)
	}
	n.PointSystem(inSpace(false, "10.9.0.0/16"), false)
	if f.rule == nil {
		t.Error("connected again, and it lets nobody in")
	}
}

// Windows' firewall may start after thinkpol does.
func TestARefusedRuleIsTriedAgain(t *testing.T) {
	f := &ownFirewall{refuses: true}
	n := letInNetwork(f, time.Minute)
	s := inSpace(true, "100.64.0.0/10")
	n.PointSystem(s, false)
	if n.RetryAt().IsZero() {
		t.Fatal("no retry")
	}
	f.refuses = false
	n.RetrySystem(s, false)
	if f.rule == nil || !n.RetryAt().IsZero() {
		t.Errorf("tried again: lets in %+v, and the next try is at %v", f.rule, n.RetryAt())
	}
}

// A crashed run's rule goes at the next start, connecting or not, and with a quit, a
// rollback and an uninstall, which say so if it stays.
func TestADeadRunsRuleGoes(t *testing.T) {
	f := &ownFirewall{}
	d := &Device{LetIn: f.letIn, NewGuard: func() routetable.Guard { return nil }, ClearRouteTable: func(routetable.Guard) error { return nil }, ClearConfig: func(netcfg.Owner) error { return nil },
		RestoreDNS: func() error { return nil }, PassUsers: func([]uint32, *firewall.Confined) error { return nil }}
	m := Machine{Device: d, Log: slog.New(slog.DiscardHandler)}
	for _, connecting := range []bool{true, false} {
		f.rule = &firewall.MayEnter{}
		if m.Enter(connecting); f.rule != nil {
			t.Errorf("a start (connecting: %v) leaves it", connecting)
		}
	}
	f.rule = &firewall.MayEnter{}
	if left := m.Clean(); len(left) != 0 || f.rule != nil {
		t.Errorf("a quit leaves %v, rule %+v", left, f.rule)
	}
	f.refuses = true
	if left := m.Clean(); len(left) != 1 {
		t.Errorf("a quit that failed to remove it says %v is left", left)
	}
}
