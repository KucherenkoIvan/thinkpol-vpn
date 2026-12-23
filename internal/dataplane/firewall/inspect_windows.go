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

// InspectIPv6Guard lists the guard's filters, first the one that decides first,
// and after them the other programs' that may decide before them: every hard permit,
// which no later block undoes, and every filter in a sublayer as heavy as the
// guard's.
func InspectIPv6Guard(context.Context) routetable.GuardReport {
	r := routetable.GuardReport{Where: "Windows Filtering Platform sublayer \"" + guardName + "\""}
	s, err := wf.New(&wf.Options{Name: guardName + " (diag)"})
	if err != nil {
		r.Unreadable = winhost.Err("FwpmEngineOpen0", err).Error()
		return r
	}
	defer func() { _ = s.Close() }()
	filters, err := s.Rules()
	if err != nil {
		r.PresentUnknown = true
		r.RulesUnreadable = winhost.Err("FwpmFilterEnum0", err).Error()
		r.ExemptUnreadable = r.RulesUnreadable
		return r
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
	guarded := map[wf.LayerID]bool{}
	for _, l := range wfpLayers {
		guarded[l] = true
	}
	slices.SortStableFunc(filters, func(a, b *wf.Rule) int { return cmp.Compare(b.Weight, a.Weight) })
	var others []routetable.GuardRuleReport
	for _, f := range filters {
		ours, hardPermit := f.Sublayer == guardSublayer, f.HardAction && f.Action == wf.ActionPermit
		if !guarded[f.Layer] || !ours && !hardPermit && weight[f.Sublayer] != heaviest {
			continue
		}
		text := fmt.Sprintf("%v %q", f.Action, f.Name)
		if f.HardAction {
			text = "hard " + text
		}
		if ours {
			r.Present = true
			if strings.HasSuffix(f.Name, directIPv6) {
				r.Exempt = append(r.Exempt, remotePrefixes(f)...)
			}
			r.Rules = append(r.Rules, routetable.GuardRuleReport{Chain: f.Layer.String(), Text: text})
			continue
		}
		text += " of " + cmp.Or(providers[f.Provider], "an unnamed program")
		if name := adapterOf(f); name != "" {
			text += ", adapter " + name
		}
		others = append(others, routetable.GuardRuleReport{Chain: f.Layer.String(), Text: "another program's: " + text})
	}
	slices.SortFunc(r.Exempt, netip.Prefix.Compare)
	r.Exempt = slices.Compact(r.Exempt) // both layers have them
	r.Rules = append(r.Rules, others...)
	return r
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
		if !ok || c.Field != wf.FieldIPLocalInterface {
			continue
		}
		if row, err := winipcfg.LUID(luid).Interface(); err == nil {
			return row.Alias()
		}
		return fmt.Sprintf("%#x", luid)
	}
	return ""
}
