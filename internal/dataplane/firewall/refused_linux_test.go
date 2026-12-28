//go:build linux && !android

package firewall_test

import (
	"context"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

func TestRulesTheKernelRefusesAreAnError(t *testing.T) {
	ctx := context.Background()
	rules := firewall.KillSwitchRules{TUN: "thinkpol0", Allow: set(t, "192.0.2.1/32"), Direct: set(t, "192.0.2.9/32"), NoDNS: set(t)}
	exempt := routetable.Exempt{TUN: "thinkpol0"}
	pass := func(p *pair, c *firewall.Confined) (err error) {
		p.inNamespace(t, func() { err = firewall.PassUsers(nil, c) })
		return err
	}
	for name, tc := range map[string]struct {
		before, refused func(*pair, *firewall.KillSwitch, *firewall.IPv6Guard) error
		table           string // that must not be there after
	}{
		"kill switch on": {
			refused: func(_ *pair, k *firewall.KillSwitch, _ *firewall.IPv6Guard) error { return k.Apply(ctx, rules) },
			table:   firewall.KillSwitchTable,
		},
		"kill switch renewed": {
			before:  func(_ *pair, k *firewall.KillSwitch, _ *firewall.IPv6Guard) error { return k.Apply(ctx, rules) },
			refused: func(_ *pair, k *firewall.KillSwitch, _ *firewall.IPv6Guard) error { return k.Apply(ctx, rules) },
		},
		"kill switch off": {
			before:  func(_ *pair, k *firewall.KillSwitch, _ *firewall.IPv6Guard) error { return k.Apply(ctx, rules) },
			refused: func(_ *pair, k *firewall.KillSwitch, _ *firewall.IPv6Guard) error { return k.Close() },
		},
		"guard on": {
			refused: func(_ *pair, _ *firewall.KillSwitch, g *firewall.IPv6Guard) error { return g.Apply(ctx, exempt) },
			table:   firewall.GuardTable,
		},
		"guard off": {
			before:  func(_ *pair, _ *firewall.KillSwitch, g *firewall.IPv6Guard) error { return g.Apply(ctx, exempt) },
			refused: func(_ *pair, _ *firewall.KillSwitch, g *firewall.IPv6Guard) error { return g.Close() },
		},
		"programs' users": {
			refused: func(p *pair, _ *firewall.KillSwitch, _ *firewall.IPv6Guard) error {
				return pass(p, &firewall.Confined{})
			},
			table: "thinkpol-programs",
		},
		"programs' users gone": {
			before: func(p *pair, _ *firewall.KillSwitch, _ *firewall.IPv6Guard) error {
				return pass(p, &firewall.Confined{})
			},
			refused: func(p *pair, _ *firewall.KillSwitch, _ *firewall.IPv6Guard) error { return pass(p, nil) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPair(t)
			k, g := p.killSwitch(t), p.guard(t)
			if tc.before != nil {
				if err := tc.before(p, k, g); err != nil {
					t.Fatal(err)
				}
			}
			firewall.RefuseBatches(t)
			if err := tc.refused(p, k, g); err == nil {
				t.Error("no error")
			}
			if tc.table != "" && strings.Contains(p.table(t), tc.table) {
				t.Errorf("the kernel took %s: this test refuses nothing", tc.table)
			}
		})
	}
}
