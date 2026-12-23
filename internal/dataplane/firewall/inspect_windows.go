package firewall

import (
	"cmp"
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/tailscale/wf"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

// InspectIPv6Guard lists the guard's filters, and after them the other programs'
// that may decide before them or the kill switch's.
func InspectIPv6Guard(context.Context) routetable.GuardReport {
	r, others := guardSet.inspect()
	r.Rules = append(r.Rules, others...)
	return r
}

func InspectKillSwitch(context.Context) KillSwitchReport {
	r, _ := killSwitchSet.inspect()
	return KillSwitchReport{Unreadable: r.Unreadable, Where: r.Where, Present: r.Present, PresentUnknown: r.PresentUnknown,
		Rules: r.Rules, RulesUnreadable: r.RulesUnreadable}
}

// inspect lists the set's filters, first the one that decides first. The others are
// not thinkpol's: every hard permit, which no later block undoes, and every filter
// in a sublayer as heavy as ours.
func (o filterSet) inspect() (r routetable.GuardReport, others []routetable.GuardRuleReport) {
	r.Where = "Windows Filtering Platform sublayer \"" + o.name + "\""
	s, err := wf.New(&wf.Options{Name: o.name + " (diag)"})
	if err != nil {
		r.Unreadable = winhost.Err("FwpmEngineOpen0", err).Error()
		return r, nil
	}
	defer func() { _ = s.Close() }()
	filters, err := s.Rules()
	if err != nil {
		r.PresentUnknown = true
		r.RulesUnreadable = winhost.Err("FwpmFilterEnum0", err).Error()
		r.ExemptUnreadable = r.RulesUnreadable
		return r, nil
	}
	providers := map[wf.ProviderID]string{}
	if ps, err := s.Providers(); err == nil {
		for _, p := range ps {
			providers[p.ID] = p.Name
		}
	}
	sublayers, err := s.Sublayers()
	if err != nil {
		r.RulesUnreadable = winhost.Err("FwpmSubLayerEnum0", err).Error()
	}
	weight := map[wf.SublayerID]uint16{}
	for _, l := range sublayers {
		weight[l.ID] = l.Weight
	}
	asked := map[wf.LayerID]bool{}
	for _, l := range wfpLayers {
		asked[l] = true
	}
	slices.SortStableFunc(filters, func(a, b *wf.Rule) int { return cmp.Compare(b.Weight, a.Weight) })
	for _, f := range filters {
		ours, hardPermit := f.Sublayer == o.sublayer(), f.HardAction && f.Action == wf.ActionPermit
		if !asked[f.Layer] || !ours && !hardPermit && weight[f.Sublayer] != heaviest {
			continue
		}
		text := fmt.Sprintf("%v %q", f.Action, f.Name)
		if f.HardAction {
			text = "hard " + text
		}
		if name := adapterOf(f); name != "" {
			text += ", adapter " + name
		}
		switch {
		case ours:
			r.Present = true
			if n := len(remotePrefixes(f)); n > 0 {
				text += fmt.Sprintf(", %d ranges", n)
			}
			if strings.HasSuffix(f.Name, directIPv6) {
				r.Exempt = append(r.Exempt, remotePrefixes(f)...)
			}
			r.Rules = append(r.Rules, routetable.GuardRuleReport{Chain: f.Layer.String(), Text: text})
		case f.Sublayer != guardSet.sublayer() && f.Sublayer != killSwitchSet.sublayer():
			others = append(others, routetable.GuardRuleReport{Chain: f.Layer.String(),
				Text: "another program's (" + cmp.Or(providers[f.Provider], "unnamed") + "): " + text})
		}
	}
	slices.SortFunc(r.Exempt, netip.Prefix.Compare)
	r.Exempt = slices.Compact(r.Exempt) // both layers have them
	return r, others
}

func remotePrefixes(f *wf.Rule) []netip.Prefix {
	var out []netip.Prefix
	for _, c := range f.Conditions {
		switch v := c.Value.(type) {
		case netip.Prefix:
			out = append(out, v)
		case netip.Addr: // how Windows may give a single address back
			out = append(out, netip.PrefixFrom(v, v.BitLen()))
		}
	}
	return out
}

// adapterOf is the adapter a filter is for, by its name, or its LUID once it is
// gone; empty for a filter of every adapter.
func adapterOf(f *wf.Rule) string {
	for _, c := range f.Conditions {
		luid, ok := c.Value.(uint64)
		if !ok || c.Field != wf.FieldIPLocalInterface && c.Field != wf.FieldIPForwardInterface {
			continue
		}
		if row, err := winipcfg.LUID(luid).Interface(); err == nil {
			return row.Alias()
		}
		return fmt.Sprintf("%#x", luid)
	}
	return ""
}
