package domain

import (
	"net/netip"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// KillSwitchSettings is what the member and the machine's owner chose of it, and how the
// machine tells thinkpol's own traffic.
type KillSwitchSettings struct {
	On, AllowLocalNetwork bool
	// FailClosed: with the toggle off, a device whose split tunnel isn't the space's
	// still lets nothing out after a crash (PRD D4, "Crash posture").
	FailClosed       bool
	SpaceSplitTunnel bool
	// ModeLAN has no kill switch.
	ModeLAN bool
	// LinksMarked: the links' sockets pass by their mark (Linux), ahead of the refusals
	// of DNS.
	LinksMarked bool
}

// KillSwitchSettings leaves FailClosed and LinksMarked, which no choice says.
func (s Settings) KillSwitchSettings() KillSwitchSettings {
	return KillSwitchSettings{On: s.KillSwitch, AllowLocalNetwork: s.AllowLocalNetwork,
		SpaceSplitTunnel: s.Rules.SplitTunnel == rules.SplitTunnelSpace, ModeLAN: s.Mode == ModeLAN}
}

func (k KillSwitchSettings) active(meantUp bool) bool {
	return !k.ModeLAN && (k.On || k.FailClosed && meantUp && !k.SpaceSplitTunnel)
}

// AllowsRouter is whether a p2p link may have the router open a port: not where the
// kill switch may keep the local network shut.
func (k KillSwitchSettings) AllowsRouter() bool { return k.AllowLocalNetwork || !k.active(true) }

// Holds is whether the kill switch is meant to be in place now.
func (c *Connection) Holds(k KillSwitchSettings) bool {
	return !c.quit && (c.changing || k.active(c.meantUp))
}

// LocalNetwork is what goes direct and past the kill switch where the member allows it: of
// the networks the device is on, those inside the local ranges. One that overlaps the
// space's networks is left out whole. A single address is the device's own, not a network.
// IPv6 link-local addresses need no rule: they are used with their interface, and the kill
// switch lets them out anyway.
func (k KillSwitchSettings) LocalNetwork(s netmap.Section, attached func() []netip.Prefix) []netip.Prefix {
	if k.ModeLAN || !k.AllowLocalNetwork {
		return nil
	}
	out := slices.DeleteFunc(slices.Clone(attached()), func(p netip.Prefix) bool {
		var b lists.Builder
		_ = b.AddPrefix(p)
		all, _ := b.Build()
		return all.IsEmpty() || !all.Minus(lists.Local()).IsEmpty() || p.IsSingleIP() || p.Addr().Is6() && p.Addr().IsLinkLocalUnicast() ||
			p.Overlaps(s.Node.IPv4Network) || p.Overlaps(s.Node.IPv6Network)
	})
	slices.SortFunc(out, netip.Prefix.Compare)
	return slices.Compact(out)
}

// staysLocal never leaves the local network, whichever it is. Multicast is of link-local and
// site-local scope only (mDNS, SSDP): a wider scope may be routed beyond it.
var staysLocal = []netip.Prefix{
	netip.MustParsePrefix("224.0.0.0/24"),   // link-local multicast (RFC 5771)
	netip.MustParsePrefix("239.255.0.0/16"), // site-local scope (RFC 2365)
	netip.MustParsePrefix("255.255.255.255/32"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff02::/16"), // link-local scope (RFC 4291)
	netip.MustParsePrefix("ff05::/16"), // site-local scope
}

// MayLeave is what goes past a kill switch that holds.
type MayLeave struct {
	// Tunnel: what goes into it, and what the rules send direct.
	Tunnel bool
	Allow  *lists.Set
	// NoDNS are those of Allow that get no DNS.
	NoDNS *lists.Set
}

// MayLeave lets out the entry nodes (none while out of the map), the local network
// where the member allows it, and the tunnel once it runs and routed says the OS sends
// traffic there. Until then the OS is back on its own resolvers, a home router that
// forwards lookups in the clear, so the local network gets no DNS. An entry node on it
// with its transport on a DNS port is spared where links have no mark, or its link
// couldn't come up.
func (c *Connection) MayLeave(k KillSwitchSettings, routed bool, entries []netip.AddrPort, localNetwork []netip.Prefix) MayLeave {
	l := MayLeave{Tunnel: routed && c.state == ConnectionRunning}
	var allow, local, onDNSPort lists.Builder
	for _, e := range entries {
		p := netip.PrefixFrom(e.Addr(), e.Addr().BitLen())
		_ = allow.AddPrefix(p)
		if !k.LinksMarked && (e.Port() == 53 || e.Port() == 853) {
			_ = onDNSPort.AddPrefix(p)
		}
	}
	if k.AllowLocalNetwork {
		for _, p := range slices.Concat(localNetwork, staysLocal) {
			_ = local.AddPrefix(p)
		}
		lan, _ := local.Build()
		allow.AddSet(lan)
		if !l.Tunnel {
			spared, _ := onDNSPort.Build()
			l.NoDNS = lan.Minus(spared)
		}
	}
	l.Allow, _ = allow.Build()
	return l
}

// JoiningMayLeave is MayLeave of a machine in no space: the links that it joins by, which the
// host knows, and the way to its first map.
func (k KillSwitchSettings) JoiningMayLeave(localNetwork []netip.Prefix) MayLeave {
	l := new(Connection).MayLeave(k, false, nil, localNetwork)
	l.Tunnel = true
	return l
}

// KillSwitchStatus is where the kill switch stands.
type KillSwitchStatus struct {
	// On and AllowLocalNetwork are what stands (Settings).
	On, AllowLocalNetwork bool
	// LocalNetwork is what KillSwitchSettings.LocalNetwork says now.
	LocalNetwork []netip.Prefix
	// Active: it is meant to hold now (On, or the crash posture while the connection is
	// meant up).
	Active bool
	// Enforced: the host holds what is meant (in place, or rightly not).
	Enforced bool
	Error    KillSwitchError
}

type KillSwitchError string

const (
	// Putting it in place failed, or it is in place but not whole, which the log says;
	// retried.
	KillSwitchApplyFailed KillSwitchError = "apply_failed"
	// Retried.
	KillSwitchRemoveFailed KillSwitchError = "remove_failed"
	KillSwitchUnsupported  KillSwitchError = "unsupported"
	// The node hasn't put it as meant yet: it hasn't started, or leaves the host as it
	// is (Membership.KeepsHostAsFound).
	KillSwitchNotApplied KillSwitchError = "not_applied"
)
