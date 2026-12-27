package domain

import (
	"net/netip"

	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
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
		for _, p := range localNetwork {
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
