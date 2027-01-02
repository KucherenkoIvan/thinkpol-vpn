package host

import (
	"errors"
	"log/slog"
	"net/netip"
	"runtime"
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ifbind"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/repeater"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// LinksMarked and LinksNeedRoutes are this OS's (Device).
const (
	LinksMarked     = runtime.GOOS == "linux"
	LinksNeedRoutes = runtime.GOOS == "darwin"
)

// LinkControl has a link's socket leave around the TUN. Where the TUN takes everything
// (routesAll, asked at every dial), Linux's mark alone takes it there, by whichever interface
// main has now.
func LinkControl(routesAll func() bool) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		if LinksMarked && routesAll() {
			return routetable.SocketControl()(network, address, c)
		}
		return PhysicalControl(network, address, c)
	}
}

// PhysicalControl has a device's links leave by the physical network, around the TUN
// and another VPN. With no way there the socket doesn't open. The mark is what Linux's
// kill switch and routes know a link by. What Linux dials at this computer's own address
// isn't bound: a container's published port is one, and a bound socket's packets would
// go out of the network card instead of to the container.
func PhysicalControl(network, address string, c syscall.RawConn) error {
	if LinksMarked {
		if err := routetable.SocketControl()(network, address, c); err != nil {
			return err
		}
		if to, err := netip.ParseAddrPort(address); err == nil && netcfg.OnThisComputer(to.Addr()) {
			return nil
		}
	}
	return ifbind.Control(func(to netip.Addr) (ifbind.Interface, error) {
		r, index, err := netcfg.PhysicalRoute(to)
		return ifbind.Interface{Name: r.Interface, Index: index}, err
	})(network, address, c)
}

// PhysicalInterface is the one of the default route of a's family, "" without one.
func PhysicalInterface(a netip.Addr) string {
	family := netcfg.IPv4
	if a.Unmap().Is6() {
		family = netcfg.IPv6
	}
	r, _, err := netcfg.PhysicalDefault(family)
	if err != nil {
		return ""
	}
	return r.Interface
}

// Repeater is how a repeater gets to the local network, beside the tunnel.
func Repeater(log *slog.Logger) repeater.Options {
	o := repeater.Options{Way: localNetwork, Log: log}
	if LinksMarked {
		o.Control = routetable.SocketControl()
	}
	return o
}

func localNetwork() (w repeater.Way, err error) {
	r, index, err := netcfg.PhysicalDefault(netcfg.IPv4)
	if err != nil {
		return w, err
	}
	if !r.Gateway.IsValid() {
		return w, errors.New("host: the way out isn't a local network's")
	}
	w.Interface = ifbind.Interface{Name: r.Interface, Index: index}
	if w.IPv4, err = netcfg.AddressBeside(r.Gateway, index); err == nil {
		w.LinkLocal, err = netcfg.AddressBeside(netip.MustParseAddr("fe80::"), index)
	}
	return w, err
}

// PhysicalNetwork is its gateway and this machine's address there; zero where there is
// none.
func PhysicalNetwork() (local, gateway netip.Addr) {
	r, index, err := netcfg.PhysicalDefault(netcfg.IPv4)
	if err != nil || !r.Gateway.IsValid() {
		return local, gateway
	}
	if local, err = netcfg.AddressBeside(r.Gateway, index); err != nil {
		return netip.Addr{}, gateway
	}
	return local, r.Gateway
}
