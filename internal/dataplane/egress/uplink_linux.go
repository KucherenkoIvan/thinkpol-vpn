//go:build linux && !android

package egress

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// FindUplink looks in the current network namespace. One uplink carries both
// families: the IPv4 default route's interface, or the IPv6 one's on a node
// without IPv4. IPv6 is on only if it leaves by that interface too.
func FindUplink() (Uplink, error) {
	h, err := netlink.NewHandle(unix.NETLINK_ROUTE)
	if err != nil {
		return Uplink{}, fmt.Errorf("egress: %w", err)
	}
	defer h.Close()
	return findUplink(h)
}

// FindInterface looks for name in the current network namespace. Unlike the
// uplink's, its families need no public address: what is behind it (a VPN
// provider) translates again.
func FindInterface(name string) (Interface, error) {
	h, err := netlink.NewHandle(unix.NETLINK_ROUTE)
	if err != nil {
		return Interface{}, fmt.Errorf("egress: %w", err)
	}
	defer h.Close()
	return findInterface(h, name)
}

func findInterface(h *netlink.Handle, name string) (Interface, error) {
	link, err := h.LinkByName(name)
	switch {
	case errors.As(err, new(netlink.LinkNotFoundError)):
		return Interface{}, fmt.Errorf("%w: no %s", ErrInterfaceDown, name)
	case err != nil:
		return Interface{}, fmt.Errorf("egress: interface %s: %w", name, err)
	case link.Attrs().Name != name: // an alternative name, which nftables doesn't match
		return Interface{}, fmt.Errorf("%w: %s is %s", ErrInterfaceDown, name, link.Attrs().Name)
	case link.Attrs().Flags&net.FlagUp == 0:
		return Interface{}, fmt.Errorf("%w: %s is down", ErrInterfaceDown, name)
	case link.Attrs().RawFlags&(unix.IFF_POINTOPOINT|unix.IFF_NOARP) == 0:
		return Interface{}, fmt.Errorf("%w: %s", ErrNeedsGateway, name)
	}
	in := Interface{Uplink: Uplink{Name: name}}
	addrs, err := h.AddrList(link, netlink.FAMILY_ALL)
	if err != nil {
		return Interface{}, fmt.Errorf("egress: addresses of %s: %w", name, err)
	}
	for _, a := range addrs {
		ip, ok := netip.AddrFromSlice(a.IP)
		if ip = ip.Unmap(); !ok || !ip.IsGlobalUnicast() {
			continue
		}
		in.Addrs = append(in.Addrs, ip)
		in.IPv4, in.IPv6 = in.IPv4 || ip.Is4(), in.IPv6 || ip.Is6()
	}
	if len(in.Addrs) == 0 {
		return Interface{}, fmt.Errorf("%w: %s has no address", ErrInterfaceDown, name)
	}
	return in, nil
}

// An uplink with only unique local addresses has no IPv6 internet to masquerade
// to.
var ula = netip.MustParsePrefix("fc00::/7")

func findUplink(h *netlink.Handle) (Uplink, error) {
	v4, err := defaultLink(h, netlink.FAMILY_V4)
	if err != nil {
		return Uplink{}, err
	}
	v6, err := defaultLink(h, netlink.FAMILY_V6)
	if err != nil {
		return Uplink{}, err
	}
	var up Uplink
	index := v4
	switch {
	case v4 != 0:
		up.IPv4 = true
	case v6 != 0:
		index = v6
	default:
		return Uplink{}, ErrNoUplink
	}
	link, err := h.LinkByIndex(index)
	if err != nil {
		return Uplink{}, fmt.Errorf("egress: uplink %d: %w", index, err)
	}
	up.Name = link.Attrs().Name
	if v6 == index {
		addrs, err := h.AddrList(link, netlink.FAMILY_V6)
		if err != nil {
			return Uplink{}, fmt.Errorf("egress: addresses of %s: %w", up.Name, err)
		}
		up.IPv6 = slices.ContainsFunc(addrs, func(a netlink.Addr) bool {
			ip, ok := netip.AddrFromSlice(a.IP)
			return ok && ip.Is6() && !ip.Is4In6() && ip.IsGlobalUnicast() && !ula.Contains(ip)
		})
	}
	return up, nil
}

// defaultLink is the interface index of the family's preferred default route in
// the main table, 0 without one. A multipath route counts by its first next hop.
func defaultLink(h *netlink.Handle, family int) (int, error) {
	var routes []netlink.Route
	var err error
	for range 10 {
		routes, err = h.RouteListFiltered(family, &netlink.Route{Table: unix.RT_TABLE_MAIN}, netlink.RT_FILTER_TABLE)
		if !errors.Is(err, netlink.ErrDumpInterrupted) {
			break
		}
	}
	if err != nil {
		return 0, fmt.Errorf("egress: default routes: %w", err)
	}
	best, index := -1, 0
	for _, r := range routes {
		if r.Dst != nil {
			if ones, _ := r.Dst.Mask.Size(); ones != 0 {
				continue
			}
		}
		if r.Type != unix.RTN_UNICAST {
			continue
		}
		link := r.LinkIndex
		if link == 0 && len(r.MultiPath) > 0 {
			link = r.MultiPath[0].LinkIndex
		}
		if link == 0 {
			continue
		}
		if best < 0 || r.Priority < best {
			best, index = r.Priority, link
		}
	}
	return index, nil
}
