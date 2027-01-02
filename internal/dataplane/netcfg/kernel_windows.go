package netcfg

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"

	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

// AdapterGUID is the interface GUID of the TUN thinkpol makes under this name,
// always the same, and how thinkpol tells its adapter from every other. Windows
// keeps an interface's settings and its network's category by it.
func AdapterGUID(name string) windows.GUID {
	h := sha256.Sum256([]byte("thinkpol TUN " + name))
	g := windows.GUID{Data1: binary.BigEndian.Uint32(h[:]), Data2: binary.BigEndian.Uint16(h[4:]), Data3: binary.BigEndian.Uint16(h[6:]), Data4: [8]byte(h[8:16])}
	g.Data3 = g.Data3&0x0fff | 0x8000 // RFC 9562's version 8: made our own way
	g.Data4[0] = g.Data4[0]&0x3f | 0x80
	return g
}

type osKernel struct{}

func (osKernel) interfaces() ([]winIfc, error) {
	rows, err := winipcfg.GetIfTable2Ex(winipcfg.MibIfEntryNormal)
	if err != nil {
		return nil, winhost.Err("GetIfTable2Ex", err)
	}
	ips, err := winipcfg.GetIPInterfaceTable(windows.AF_UNSPEC)
	if err != nil {
		return nil, winhost.Err("GetIpInterfaceTable", err)
	}
	byLUID := map[winipcfg.LUID][2]winipcfg.MibIPInterfaceRow{}
	for _, ip := range ips {
		both := byLUID[ip.InterfaceLUID]
		if ip.Family == windows.AF_INET {
			both[0] = ip
		} else {
			both[1] = ip
		}
		byLUID[ip.InterfaceLUID] = both
	}
	var out []winIfc
	for i := range rows {
		r := &rows[i]
		if r.InterfaceAndOperStatusFlags&winipcfg.IAOSFFilterInterface != 0 {
			continue // a filter driver's view of an adapter that is listed itself
		}
		both := byLUID[r.InterfaceLUID]
		out = append(out, winIfc{
			name: r.Alias(), index: int(r.InterfaceIndex), up: r.AdminStatus == winipcfg.NetIfAdminStatusUp,
			connected: r.OperStatus == winipcfg.IfOperStatusUp, loopback: r.Type == winipcfg.IfTypeSoftwareLoopback,
			mtu: ipMTU(both[0].NLMTU, both[1].NLMTU), ours: r.InterfaceGUID == AdapterGUID(r.Alias()),
			metric4: both[0].Metric, metric6: both[1].Metric,
		})
	}
	return out, nil
}

func (osKernel) routes() ([]winRoute, error) {
	rows, err := winipcfg.GetIPForwardTable2(windows.AF_UNSPEC)
	if err != nil {
		return nil, winhost.Err("GetIpForwardTable2", err)
	}
	out := make([]winRoute, len(rows))
	for i := range rows {
		r := &rows[i]
		out[i] = winRoute{dst: r.DestinationPrefix.Prefix(), gw: r.NextHop.Addr().WithZone(""), index: int(r.InterfaceIndex), metric: r.Metric,
			system: r.Protocol != winipcfg.RouteProtocolNetMgmt}
	}
	return out, nil
}

func luidOf(index int) (winipcfg.LUID, error) {
	luid, err := winipcfg.LUIDFromIndex(uint32(index))
	return luid, winhost.Err(fmt.Sprintf("ConvertInterfaceIndexToLuid %d", index), err)
}

func (osKernel) addRoute(r winRoute) error {
	luid, err := luidOf(r.index)
	if err != nil {
		return err
	}
	return winhost.Err("CreateIpForwardEntry2", luid.AddRoute(r.dst, r.gw, r.metric))
}

func (osKernel) setMetric(r winRoute, metric uint32) error {
	luid, err := luidOf(r.index)
	if err != nil {
		return err
	}
	row, err := luid.Route(r.dst, r.gw)
	if err != nil {
		return winhost.Err("GetIpForwardEntry2", err)
	}
	row.Metric = metric
	return winhost.Err("SetIpForwardEntry2", row.Set())
}

func (osKernel) delRoute(r winRoute) error {
	luid, err := luidOf(r.index)
	if err != nil {
		return err
	}
	// Not LUID.DeleteRoute: it looks each route up first, which takes 11 ms among
	// a country's 8,700, 98 s for all.
	var row winipcfg.MibIPforwardRow2
	row.Init()
	row.InterfaceLUID = luid
	if err := errors.Join(row.DestinationPrefix.SetPrefix(r.dst), row.NextHop.SetAddr(r.gw)); err != nil {
		return err
	}
	return winhost.Err("DeleteIpForwardEntry2", row.Delete())
}

func (osKernel) addrs(index int) ([]netip.Prefix, error) {
	rows, err := winipcfg.GetUnicastIPAddressTable(windows.AF_UNSPEC)
	if err != nil {
		return nil, winhost.Err("GetUnicastIpAddressTable", err)
	}
	var out []netip.Prefix
	for i := range rows {
		a := rows[i].Address.Addr()
		if int(rows[i].InterfaceIndex) == index && !a.IsLinkLocalUnicast() {
			out = append(out, netip.PrefixFrom(a.WithZone(""), int(rows[i].OnLinkPrefixLength)))
		}
	}
	return out, nil
}

func (osKernel) addAddr(index int, p netip.Prefix) error {
	luid, err := luidOf(index)
	if err != nil {
		return err
	}
	if p.Addr().Is6() {
		if _, err := luid.IPInterface(windows.AF_INET6); errors.Is(err, windows.ERROR_NOT_FOUND) {
			return errors.New(`the adapter has no IPv6, which the space's addresses need: Windows has it off (DisabledComponents under HKLM\SYSTEM\CurrentControlSet\Services\Tcpip6\Parameters, or the adapter's bindings)`)
		}
	}
	return winhost.Err("CreateUnicastIpAddressEntry", luid.AddIPAddress(p))
}

func (osKernel) delAddr(index int, p netip.Prefix) error {
	luid, err := luidOf(index)
	if err != nil {
		return err
	}
	return winhost.Err("DeleteUnicastIpAddressEntry", luid.DeleteIPAddress(p))
}

// setMTU leaves IPv6's alone below the least it can have: the overlay has no
// IPv6 then.
func (osKernel) setMTU(index, mtu int) error {
	luid, err := luidOf(index)
	if err != nil {
		return err
	}
	set := func(family winipcfg.AddressFamily) error {
		return SetIPInterface(luid, family, func(r *winipcfg.MibIPInterfaceRow) { r.NLMTU = uint32(mtu) })
	}
	if err := set(windows.AF_INET); err != nil {
		return err
	}
	if mtu < minIPv6MTU {
		return nil
	}
	if err := set(windows.AF_INET6); err != nil && !errors.Is(err, windows.ERROR_NOT_FOUND) {
		return err
	}
	return nil
}

// SetIPInterface changes one family's settings on an interface.
func SetIPInterface(luid winipcfg.LUID, family winipcfg.AddressFamily, change func(*winipcfg.MibIPInterfaceRow)) error {
	name := "IPv4"
	if family == windows.AF_INET6 {
		name = "IPv6"
	}
	row, err := luid.IPInterface(family)
	if err != nil {
		return winhost.Err("GetIpInterfaceEntry "+name, err)
	}
	change(row)
	if family == windows.AF_INET {
		row.SitePrefixLength = 0 // the call refuses any other
	}
	return winhost.Err("SetIpInterfaceEntry "+name, row.Set())
}

// watch counts every change but the routes thinkpol adds to its adapter: a host route or an
// adapter of anyone's can take an address ahead of ours. Those for multicast count there
// too, as Windows may put them back.
func (osKernel) watch(ctx context.Context, events *watchTally) (<-chan struct{}, error) {
	ch := make(chan struct{}, 1)
	signal := func(e watchEvent) {
		events.add(e)
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	routes, err := winipcfg.RegisterRouteChangeCallback(func(t winipcfg.MibNotificationType, r *winipcfg.MibIPforwardRow2) {
		l, err := r.InterfaceLUID.Interface() // fails for one that just went
		ours := err == nil && l.InterfaceGUID == AdapterGUID(l.Alias())
		switch {
		case !ours:
			signal(eventRoute)
		case t != winipcfg.MibAddInstance || (winRoute{dst: r.DestinationPrefix.Prefix()}).multicast():
			signal(eventOwnRoute)
		}
	})
	if err != nil {
		return nil, winhost.Err("NotifyRouteChange2", err)
	}
	links, err := winipcfg.RegisterInterfaceChangeCallback(func(winipcfg.MibNotificationType, *winipcfg.MibIPInterfaceRow) { signal(eventLink) })
	if err != nil {
		return nil, errors.Join(winhost.Err("NotifyIpInterfaceChange", err), winhost.Err("CancelMibChangeNotify2", routes.Unregister()))
	}
	addrs, err := winipcfg.RegisterUnicastAddressChangeCallback(func(winipcfg.MibNotificationType, *winipcfg.MibUnicastIPAddressRow) { signal(eventAddress) })
	if err != nil {
		return nil, errors.Join(winhost.Err("NotifyUnicastIpAddressChange", err), winhost.Err("CancelMibChangeNotify2", routes.Unregister()),
			winhost.Err("CancelMibChangeNotify2", links.Unregister()))
	}
	go func() {
		<-ctx.Done()
		// Each waits for its callbacks and drops ours whatever Windows says, so
		// nothing sends after them.
		_, _, _ = routes.Unregister(), links.Unregister(), addrs.Unregister()
		close(ch)
	}()
	return ch, nil
}

// DefaultInterface is what the direct DNS upstream's sockets are bound to
// (IP_UNICAST_IF): the interface of the family's default route that leads out of the
// machine. It asks Windows per call, so a socket opened after the network changed
// follows it.
func DefaultInterface(f Family) (name string, index int, err error) {
	v, err := newWindows(OwnerRouteTable, osKernel{}, nil).view()
	if err != nil {
		return "", 0, err
	}
	r, index, err := v.uplink(f)
	return r.Interface, index, err
}

// PhysicalRoute is the route to an address by the physical network, another VPN's
// default route only where there is no other, and its interface's index.
func PhysicalRoute(to netip.Addr) (Route, int, error) {
	v, err := newWindows(OwnerRouteTable, osKernel{}, nil).view()
	if err != nil {
		return Route{}, 0, err
	}
	return wayTo(to, physicalWays(v.ways()))
}

// AdapterLUID is what Windows' firewall knows thinkpol's TUN of this name by, a
// new one each time the TUN is made.
func AdapterLUID(name string) (uint64, error) {
	guid := AdapterGUID(name)
	luid, err := winipcfg.LUIDFromGUID(&guid)
	return uint64(luid), winhost.Err("ConvertInterfaceGuidToLuid "+name, err)
}
