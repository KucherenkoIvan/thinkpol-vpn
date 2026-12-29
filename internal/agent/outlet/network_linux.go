//go:build linux && !android

package outlet

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"syscall"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/egress"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ifbind"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
)

// findNetwork takes the uplink named, or the main table's default route's. On an error the
// network has no uplink. overlay are the machine's own addresses there: its tunnel is no way out.
func findNetwork(named string, overlay []netip.Addr) (Network, error) {
	n := Network{On: netcfg.InterfaceSubnets()}
	own, err := net.InterfaceAddrs()
	if err != nil {
		return n, err
	}
	n.Own = plain(own)
	on, err := onLink()
	if err != nil {
		return n, err
	}
	n.On = append(n.On, on...)
	first, ferr := egress.FindUplink()
	up, err := first, ferr
	if named != "" {
		i, ierr := egress.FindInterface(named)
		up, err = i.Uplink, ierr
		if up.IPv6 { // a socket bound to an interface needs a route by it, but for IPv4's
			_, rerr := netlink.RouteGetWithOptions(net.ParseIP("2000::"), &netlink.RouteGetOptions{Oif: named})
			up.IPv6 = rerr == nil
		}
	}
	if err != nil {
		return n, err
	}
	ifc, err := net.InterfaceByName(up.Name)
	if err != nil {
		return n, fmt.Errorf("%w: %w", egress.ErrInterfaceDown, err)
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		return n, err
	}
	leaves := plain(addrs)
	if slices.ContainsFunc(leaves, func(a netip.Addr) bool { return slices.Contains(overlay, a) }) {
		return n, fmt.Errorf("%w: %s is thinkpol's own", egress.ErrNeedsGateway, up.Name)
	}
	if up.Name != first.Name && strict(up.Name) {
		return n, fmt.Errorf("%w: rp_filter drops what comes back by %s: run sysctl -w net.ipv4.conf.%s.rp_filter=2", egress.ErrNeedsGateway, up.Name, up.Name)
	}
	if err := bindable(up.Name); err != nil {
		return n, err
	}
	n.Uplink, n.IPv4, n.IPv6 = up.Name, up.IPv4, up.IPv6
	n.Leaves = slices.DeleteFunc(leaves, netip.Addr.Is6) // IPv6 ones come and go by themselves
	return n, nil
}

func plain(addrs []net.Addr) (out []netip.Addr) {
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil {
			out = append(out, p.Addr().Unmap())
		}
	}
	return out
}

// onLink are the networks that the main table has no gateway to, but on a point-to-point
// interface, which may have half the internet: an address says its network only where it has
// one, and IPv6's may not.
func onLink() (out []netip.Prefix, err error) {
	routes, err := netlink.RouteListFiltered(netlink.FAMILY_ALL, &netlink.Route{Table: unix.RT_TABLE_MAIN}, netlink.RT_FILTER_TABLE)
	if err != nil {
		return nil, fmt.Errorf("the networks this machine is on: %w", err)
	}
	pointToPoint := map[int]bool{}
	ifcs, err := net.Interfaces()
	for _, i := range ifcs {
		pointToPoint[i.Index] = i.Flags&net.FlagPointToPoint != 0
	}
	for _, r := range routes {
		if r.Dst == nil || r.Gw != nil || r.Via != nil || len(r.MultiPath) > 0 || pointToPoint[r.LinkIndex] {
			continue
		}
		if p, err := netip.ParsePrefix(r.Dst.String()); err == nil && p.Bits() > 0 {
			out = append(out, p)
		}
	}
	return out, err
}

// strict is whether the kernel drops what comes in by an interface that it wouldn't send the
// answer by. It takes the greater of the two.
func strict(name string) bool {
	filter := func(of string) string {
		b, _ := os.ReadFile("/proc/sys/net/ipv4/conf/" + of + "/rp_filter")
		return strings.TrimSpace(string(b))
	}
	return max(filter("all"), filter(name)) == "1"
}

func bindable(name string) error {
	c, err := net.ListenUDP("udp", nil)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	if err := ifbind.ByName(name)("udp4", "", raw); errors.Is(err, unix.EPERM) {
		return fmt.Errorf("%w: only the superuser binds to an interface here, as before Linux 5.7", egress.ErrUnsupported)
	} else if err != nil {
		return fmt.Errorf("%w: %w", egress.ErrInterfaceDown, err)
	}
	return nil
}

// matters is whether a message may change what findNetwork finds. Other tables than the main
// one get a country's routes at once.
func matters(m *syscall.NetlinkMessage) bool {
	isRoute := m != nil && (m.Header.Type == unix.RTM_NEWROUTE || m.Header.Type == unix.RTM_DELROUTE)
	return !isRoute || len(m.Data) > 4 && m.Data[4] == unix.RT_TABLE_MAIN
}
