package netcfg

import (
	"net"
	"net/netip"
	"slices"
)

// Inspection is what the kernel holds of the owners' routes and rules. An
// Unreadable field says why its list couldn't be read.
type Inspection struct {
	Routes           []HostRoute
	RoutesUnreadable string
	// UnrecordedProto2 are, on macOS, the routes carrying routeFlag that no
	// owner's record names (Owner 0): another program's, or an agent's it
	// didn't record.
	UnrecordedProto2 []HostRoute
	Rules            []HostRule
	RulesUnreadable  string
}

type HostRoute struct {
	Owner  Owner
	Family Family
	Dst    netip.Prefix
	// Type is "unicast", "throw", "unreachable", "blackhole", "prohibit" or
	// the kernel's number.
	Type      string
	Gateway   netip.Addr
	Interface string
	// Metric and Table are the kernel's (Linux: 254 is main, an IPv6 route
	// added with metric 0 has 1024); 0 on macOS.
	Metric int
	Table  int
	// Scope is an RTF_IFSCOPE route's interface (macOS).
	Scope string
}

type HostRule struct {
	Owner    Owner
	Family   Family
	Priority int
	// Table is the kernel's number (254 is main).
	Table      int
	Src, Dst   netip.Prefix
	Oif        string
	Mark, Mask uint32
	Invert     bool
	// Proto, SrcPort, DstPort and UID are 0 without one.
	Proto            uint8
	SrcPort, DstPort uint16
	UID              uint32
	// SuppressPrefixlen is -1 without one.
	SuppressPrefixlen int
	// Action is "lookup", "goto", "nop", "blackhole", "unreachable",
	// "prohibit", or the kernel's number.
	Action string
	// Other: the rule has something netcfg never sets (an iif, a
	// range of ports, a partial mark mask...). The action is apart.
	Other bool
}

type InterfaceReport struct {
	// Unreadable says why the interface couldn't be read; the rest is then
	// empty.
	Unreadable string
	Name       string
	Index      int
	MTU        int
	// Up and Running are the OS's IFF_UP and IFF_RUNNING.
	Up, Running bool
	Addrs       []netip.Prefix
}

func InspectInterface(name string) InterfaceReport {
	ifc, err := net.InterfaceByName(name)
	if err != nil {
		return InterfaceReport{Unreadable: err.Error()}
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		return InterfaceReport{Unreadable: err.Error()}
	}
	r := InterfaceReport{
		Name: ifc.Name, Index: ifc.Index, MTU: ifc.MTU,
		Up: ifc.Flags&net.FlagUp != 0, Running: ifc.Flags&net.FlagRunning != 0,
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			ip, ok := netip.AddrFromSlice(n.IP)
			ones, _ := n.Mask.Size()
			if ok {
				r.Addrs = append(r.Addrs, netip.PrefixFrom(ip.Unmap(), ones))
			}
		}
	}
	slices.SortFunc(r.Addrs, func(a, b netip.Prefix) int { return a.Addr().Compare(b.Addr()) })
	return r
}
