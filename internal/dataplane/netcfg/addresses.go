package netcfg

import (
	"net"
	"net/netip"
	"slices"
)

// InterfaceSubnets are the networks of the host's interfaces that are up and
// have a carrier, a container bridge's included, but not those of loopback and
// point-to-point ones (the TUN, another VPN's). An interface that can't be read
// has none, so what isn't known stays in the tunnel.
func InterfaceSubnets() []netip.Prefix {
	ifcs, _ := net.Interfaces()
	var out []netip.Prefix
	for _, ifc := range ifcs {
		addrs, _ := ifc.Addrs()
		out = append(out, subnetsOf(ifc.Flags, addrs)...)
	}
	return out
}

func subnetsOf(flags net.Flags, addrs []net.Addr) []netip.Prefix {
	const on = net.FlagUp | net.FlagRunning
	if flags&(on|net.FlagLoopback|net.FlagPointToPoint) != on {
		return nil
	}
	var out []netip.Prefix
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil {
			out = append(out, p.Masked())
		}
	}
	return out
}

func OnThisComputer(a netip.Addr) bool {
	own, _ := net.InterfaceAddrs()
	return slices.ContainsFunc(own, func(o net.Addr) bool {
		n, ok := o.(*net.IPNet)
		return ok && n.IP.Equal(a.AsSlice())
	})
}

// AddressBeside is the interface's own address in a network that has gateway too, if any.
func AddressBeside(gateway netip.Addr, index int) (own netip.Addr, err error) {
	ifc, err := net.InterfaceByIndex(index)
	if err != nil {
		return own, err
	}
	addrs, _ := ifc.Addrs()
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Contains(gateway) {
			own = p.Addr()
		}
	}
	return own, nil
}

// IPv4Of are the interface's own, and none where it can't be read.
func IPv4Of(index int) []netip.Addr {
	ifc, err := net.InterfaceByIndex(index)
	if err != nil {
		return nil
	}
	addrs, _ := ifc.Addrs()
	var out []netip.Addr
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() {
			out = append(out, p.Addr())
		}
	}
	return out
}
