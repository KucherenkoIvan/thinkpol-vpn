//go:build linux && !android

package supervisor

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"time"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
)

// wiring is one worker process's veth pair and the space end's configuration. The
// root end goes with the process's network namespace, and with it every address,
// neighbour and route the root namespace has for the space.
type wiring struct {
	link    string
	space   netcfg.Configurator
	ns      *os.File
	transit transit
}

// wire creates w's veth pair and configures both ends. Permanent neighbour entries
// make ARP and ND unnecessary: the isolation tables drop them from spaces. The
// space's routes are OwnerSupervisor's, so the worker's own configurator (overlay)
// can't take them.
func (s *Supervisor) wire(w *worker, ns *os.File) (*wiring, error) {
	wd := &wiring{ns: ns, transit: w.transit}
	// A slot is reused, and a crashed incarnation's cleanup may have raced:
	// delete any leftover of the name.
	if old, err := netlink.LinkByName(w.link); err == nil {
		_ = netlink.LinkDel(old)
	}
	veth := &netlink.Veth{
		LinkAttrs:     netlink.LinkAttrs{Name: w.link},
		PeerName:      SpaceInterface,
		PeerNamespace: netlink.NsFd(int(ns.Fd())),
	}
	if err := netlink.LinkAdd(veth); err != nil {
		return nil, fmt.Errorf("add veth %s: %w", w.link, err)
	}
	wd.link = w.link
	rootLink, err := netlink.LinkByName(w.link)
	if err != nil {
		return wd, err
	}
	// The root end takes no router advertisements from the space: with IPv6
	// forwarding on, accept_ra 1 is ignored, but 2 is not. Where /proc/sys is
	// read-only (a container) the end has the default's value, so the hint
	// names that.
	if err := ensureSysctl(s.opts.sysctls, "net/ipv6/conf/"+w.link+"/accept_ra", "0", "net/ipv6/conf/default/accept_ra",
		func(v string) bool { return v == "0" }); err != nil {
		return wd, err
	}
	for _, p := range w.transit.root {
		if err := netlink.AddrAdd(rootLink, &netlink.Addr{IPNet: ipNet(p), Flags: unix.IFA_F_NODAD}); err != nil {
			return wd, fmt.Errorf("address %v on %s: %w", p, w.link, err)
		}
	}
	if err := netlink.LinkSetUp(rootLink); err != nil {
		return wd, fmt.Errorf("bring %s up: %w", w.link, err)
	}

	cfg, err := netcfg.NewInNamespace(fmt.Sprintf("/proc/self/fd/%d", ns.Fd()), netcfg.OwnerSupervisor)
	if err != nil {
		return wd, err
	}
	wd.space = cfg
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = cfg.Apply(ctx, netcfg.Config{
		Interfaces: []netcfg.Interface{
			{Name: "lo", Up: true},
			{Name: SpaceInterface, Addrs: w.transit.space[:], Up: true},
		},
		Routes: []netcfg.Route{
			{Dst: netip.PrefixFrom(netip.IPv4Unspecified(), 0), Gateway: w.transit.root[0].Addr(), Interface: SpaceInterface},
			{Dst: netip.PrefixFrom(netip.IPv6Unspecified(), 0), Gateway: w.transit.root[1].Addr(), Interface: SpaceInterface},
		},
	})
	if err != nil {
		return wd, fmt.Errorf("configure the space's end: %w", err)
	}
	if err := s.addNeighbours(w, ns, rootLink); err != nil {
		return wd, fmt.Errorf("neighbours: %w", err)
	}
	// The worker has no /proc to set its sysctls through.
	if err := setNetSysctls(int(ns.Fd()), baselineSysctls); err != nil {
		return wd, fmt.Errorf("space sysctls: %w", err)
	}
	if err := applySpaceTable(ns, w.transit, s.currentSpaceEgress(w)); err != nil {
		return wd, fmt.Errorf("the space's egress table: %w", err)
	}
	return wd, nil
}

func (s *Supervisor) addNeighbours(w *worker, ns *os.File, rootLink netlink.Link) error {
	h, err := netlink.NewHandleAt(netns.NsHandle(ns.Fd()))
	if err != nil {
		return err
	}
	defer h.Close()
	spaceLink, err := h.LinkByName(SpaceInterface)
	if err != nil {
		return err
	}
	rootMAC, spaceMAC := rootLink.Attrs().HardwareAddr, spaceLink.Attrs().HardwareAddr
	for i := range w.transit.root {
		rootAddr, spaceAddr := w.transit.root[i].Addr(), w.transit.space[i].Addr()
		if err := netlink.NeighSet(&netlink.Neigh{
			LinkIndex: rootLink.Attrs().Index, State: unix.NUD_PERMANENT,
			IP: net.IP(spaceAddr.AsSlice()), HardwareAddr: spaceMAC,
		}); err != nil {
			return fmt.Errorf("root end for %v: %w", spaceAddr, err)
		}
		if err := h.NeighSet(&netlink.Neigh{
			LinkIndex: spaceLink.Attrs().Index, State: unix.NUD_PERMANENT,
			IP: net.IP(rootAddr.AsSlice()), HardwareAddr: rootMAC,
		}); err != nil {
			return fmt.Errorf("space end for %v: %w", rootAddr, err)
		}
	}
	return nil
}

// followEgress does nothing in container mode (a nil wiring): the container's table
// is rebuilt by the supervisor's apply.
func (wd *wiring) followEgress(e spaceEgress) error {
	if wd == nil {
		return nil
	}
	return applySpaceTable(wd.ns, wd.transit, e)
}

func (wd *wiring) unwire() error {
	if wd == nil {
		return nil
	}
	var errs []error
	if wd.space != nil {
		errs = append(errs, wd.space.Close())
	}
	if wd.link != "" {
		if l, err := netlink.LinkByName(wd.link); err == nil {
			if err := netlink.LinkDel(l); err != nil && !errors.Is(err, unix.ENODEV) {
				errs = append(errs, fmt.Errorf("delete %s: %w", wd.link, err))
			}
		} else if !errors.As(err, new(netlink.LinkNotFoundError)) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func ipNet(p netip.Prefix) *net.IPNet {
	return &net.IPNet{IP: p.Addr().AsSlice(), Mask: net.CIDRMask(p.Bits(), p.Addr().BitLen())}
}
