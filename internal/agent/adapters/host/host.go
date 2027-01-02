package host

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/sites"
)

// Namespace is what any data plane needs of its network namespace, a server's worker's
// included.
type Namespace struct {
	// NewConfigurator allows one owner per network namespace: a second node agent fails
	// before anything changed.
	NewConfigurator func(o netcfg.Owner) (netcfg.Configurator, error)
	NewTUN          func(name string, mtu int) (wgtun.Device, error)
}

// Device is what only a device's data plane uses of the host; a server's worker never
// gets one. Every func is set.
type Device struct {
	// NewGuard returns nil where the host has no leak guard yet.
	NewGuard func() routetable.Guard
	// A nil guard is none.
	NewRouteTable func(log *slog.Logger, guard routetable.Guard) (RouteTable, error)
	// ClearConfig removes what a dead configurator of one owner left.
	ClearConfig func(o netcfg.Owner) error
	// ClearRouteTable needs the leak guard the enforcement ran with.
	ClearRouteTable func(guard routetable.Guard) error
	// NewRepeater makes one with [Repeater]. Nil, or one that returns nil: the node carries
	// no broadcasts.
	NewRepeater  func(log *slog.Logger) dataplane.Repeater
	SetSystemDNS func(c dns.SystemConfig) (dns.System, error)
	// RestoreDNS puts back what a crashed run left in the OS's resolver configuration.
	RestoreDNS func() error
	// SystemUpstreams are the resolvers the OS used before the node pointed it at its
	// own.
	SystemUpstreams func(exclude []netip.Addr) ([]netip.Addr, error)
	// Subnets are the networks the host is on (netcfg.InterfaceSubnets).
	Subnets func() []netip.Prefix
	// NewKillSwitch returns nil where the host has none.
	NewKillSwitch func() Firewall
	// PassUsers is firewall.PassUsers.
	PassUsers func(users []uint32, confined *firewall.Confined) error
	// LetIn is firewall.LetIn: nil where the machine's own firewall is left to its owner.
	LetIn func(*firewall.MayEnter) error
	// KillSwitchReapply replaces the default period when set and shorter; zero in
	// production. The lab's kill-switch test shortens it.
	KillSwitchReapply time.Duration
	// LinksMarked: the kill switch and the routes know the links' sockets by a mark
	// (Linux). LinksNeedRoutes: each address a link dials needs a route (macOS).
	LinksMarked, LinksNeedRoutes bool
	// OpenSites has a TUN keep sites apart by their names and tell the OS's kernel of the
	// direct ones every renew. Nil: rules by name decide no connection. ClearSites removes
	// what a dead run told it.
	OpenSites  func(d wgtun.Device, name string, renew time.Duration, log *slog.Logger) (*sites.TUN, error)
	ClearSites func() error
	// Stack, if set, is how this process gets to the overlay, where the OS keeps it out of
	// its own TUN (Android). Its other sockets are then outside with nothing done to them.
	Stack *Stack
}

// Stack is a TCP/IP stack of the node's own.
type Stack struct {
	dns.Net
	// Sites are kept apart by the TUN, whichever resolver is running.
	Sites *dns.Sites
	// Resolver is where the OS asks for names, in place of the node's own addresses.
	Resolver netip.Addr
	// Search is told the space's zones before the route table's first Enforce: an Android
	// VPN is made with both.
	Search func(zones []string)
	// SitesChanged is called once a rule by name is another one, and the resolver and the
	// route table have it: an app may still go by what it was answered before.
	SitesChanged func()
}

// RouteTable is a routetable.Enforcer.
type RouteTable interface {
	Enforce(ctx context.Context, w routetable.Want) error
	// Changed signals that the host's network may have changed.
	Changed() <-chan struct{}
	Status() dataplane.RouteTableStatus
	Close() error
}

// Machine is a device's ports.Host, but for its programs.
type Machine struct {
	*Device
	Log *slog.Logger
}

func (m Machine) Subnets() []netip.Prefix { return m.Device.Subnets() }

func (m Machine) Enter(connecting bool) {
	if !connecting {
		// Nothing holds what a crash left in the host's routing.
		m.clearNetwork(m.Log)
	}
	m.restore()
}

func (m Machine) restore() {
	if err := m.PassUsers(nil, nil); err != nil {
		m.Log.Warn("removing the way around the kill switch of a previous run's programs failed", "err", err)
	}
	if err := m.letNobodyIn(); err != nil {
		m.Log.Warn("removing a previous run's rule from the machine's own firewall failed", "err", err)
	}
	if err := m.RestoreDNS(); err != nil {
		m.Log.Warn("DNS: restoring the system's resolver configuration left behind", "err", err)
	}
}

// Serve takes a host for a server: the kill switch that a device run left on it would refuse the
// server's traffic but to the entry nodes.
func (m Machine) Serve() {
	if err := m.removeKillSwitch(); err != nil {
		m.Log.Error("a device run's kill switch is still in place and refuses the server's traffic; thinkpol service uninstall removes it", "err", err)
	}
	m.restore()
}

func (m Machine) Clean() (left []string) {
	for _, p := range m.Clear() {
		if p.Err != nil {
			m.Log.Error("quitting or leaving: still on the host, so the service runs on", "what", p.What, "err", p.Err)
			left = append(left, p.name)
		}
	}
	return left
}

// Part is how clearing one part of a dead agent's leftovers went. Undone is only what a
// server's part can tell; a nil Err means none of it is left, whether or not there was
// any.
type Part struct {
	What string
	// name is a device's part in a domain.HostNotRestoredError.
	name   string
	Undone []string
	Err    error
}

// Clear tries each part whatever failed before.
func (d *Device) Clear() []Part {
	parts := []Part{
		{name: "routes", What: "the route table's routes and policy rules, its IPv6 leak guard, and what direct sites need of the kernel", Err: d.clearRouteTable()},
		{name: "overlay_routes", What: "the overlay's routes", Err: d.clearOverlay()},
		{name: "dns", What: "the OS's resolver configuration (what a crashed run changed, put back)", Err: d.RestoreDNS()},
		{name: "kill_switch", What: "the kill switch (" + firewall.KillSwitchPlace + ")", Err: d.removeKillSwitch()},
		{name: "programs", What: "the way around it of the transports' programs", Err: d.PassUsers(nil, nil)},
	}
	if d.LetIn != nil {
		parts = append(parts, Part{name: "let_in", What: "the rule in the machine's own firewall that lets the space's nodes in", Err: d.letNobodyIn()})
	}
	return parts
}

func (d *Device) letNobodyIn() error {
	if d.LetIn == nil {
		return nil
	}
	return d.LetIn(nil)
}

func (d *Device) removeKillSwitch() error {
	if ks := d.newKillSwitch(); ks != nil {
		return ks.Close()
	}
	return nil
}

func (d *Device) newKillSwitch() Firewall {
	if d.NewKillSwitch == nil {
		return nil
	}
	return d.NewKillSwitch()
}

func (d *Device) clearNetwork(log *slog.Logger) {
	if err := d.clearRouting(); err != nil {
		log.Warn("removing a previous run's routes failed", "err", err)
	}
}

// clearRouting clears route-table enforcement's routes first (its rejects outlive the
// TUN), then the overlay's (on macOS they go with the utun, but stay in the overlay's
// record).
func (d *Device) clearRouting() error {
	var errs []error
	if err := d.clearRouteTable(); err != nil {
		errs = append(errs, fmt.Errorf("%v: %w", netcfg.OwnerRouteTable, err))
	}
	if err := d.clearOverlay(); err != nil {
		errs = append(errs, fmt.Errorf("%v: %w", netcfg.OwnerOverlay, err))
	}
	return errors.Join(errs...)
}

func (d *Device) clearRouteTable() error {
	return errors.Join(ifSupported(d.ClearRouteTable(d.NewGuard())), d.clearSites())
}

func (d *Device) clearSites() error {
	if d.ClearSites == nil {
		return nil
	}
	return d.ClearSites()
}

func (d *Device) clearOverlay() error { return ifSupported(d.ClearConfig(netcfg.OwnerOverlay)) }

// ifSupported: there is nothing to remove where the OS has no adapter for it.
func ifSupported(err error) error {
	if errors.Is(err, errors.ErrUnsupported) {
		return nil
	}
	return err
}
