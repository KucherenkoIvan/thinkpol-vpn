package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// Host is what a device's data plane needs of its network stack, per OS.
type Host struct {
	WorkerHost
	DeviceHost
}

// WorkerHost is what any data plane needs of its network namespace, a server's
// worker's included.
type WorkerHost struct {
	// NewConfigurator allows one owner per network namespace: a second node
	// agent fails before anything changed.
	NewConfigurator func(o netcfg.Owner) (netcfg.Configurator, error)
	NewTUN          func(name string, mtu int) (wgtun.Device, error)
	Transports      func(TransportOptions) (*transport.Registry, error)
	// BlobNet zero is the node's own sockets.
	BlobNet blobs.Net
}

// DeviceHost is what only a device's data plane uses of the host; a server's worker
// never gets one. Every func is set.
type DeviceHost struct {
	// NewGuard returns nil where the host has no leak guard yet.
	NewGuard func() routetable.Guard
	// A nil guard is none.
	NewRouteTable func(log *slog.Logger, guard routetable.Guard) (RouteEnforcer, error)
	// ClearConfig removes what a dead configurator of one owner left.
	ClearConfig func(o netcfg.Owner) error
	// ClearRouteTable needs the leak guard the enforcement ran with.
	ClearRouteTable func(guard routetable.Guard) error
	SetSystemDNS    func(c dns.SystemConfig) (dns.System, error)
	// SystemUpstreams are the resolvers the OS used before the node
	// pointed it at its own.
	SystemUpstreams func(exclude []netip.Addr) ([]netip.Addr, error)
	// Subnets are the networks the host is on (netcfg.InterfaceSubnets).
	Subnets func() []netip.Prefix
	// NewKillSwitch returns nil where the host has none.
	NewKillSwitch func() KillSwitch
	// PassUsers is firewall.PassUsers.
	PassUsers func(users []uint32) error
	// KillSwitchReapply replaces the default period when set and shorter; zero
	// in production. The lab's kill-switch test shortens it.
	KillSwitchReapply time.Duration
}

func (h DeviceHost) reapplyEvery() time.Duration {
	if h.KillSwitchReapply > 0 && h.KillSwitchReapply < killSwitchReapply {
		return h.KillSwitchReapply
	}
	return killSwitchReapply
}

type RouteEnforcer interface {
	Enforce(ctx context.Context, w routetable.Want) error
	// Changed signals that the host's network may have changed.
	Changed() <-chan struct{}
	Status() dataplane.RouteTableStatus
	Close() error
}

// Platform is what a node needs of its host: one data plane's Host, and what
// touches the host outside one.
type Platform struct {
	Host
	// LockHost's lock is held until the node stops or the process ends.
	LockHost func() (func(), error)
	// RestoreDNS puts back what a crashed run left in the OS's resolver
	// configuration.
	RestoreDNS    func() error
	ConnectRecord ports.ConnectRecord
	Inspect       Inspector
	// MapPoll zero, as in production, is mapPoll; the lab sets it.
	MapPoll time.Duration
}

// ClearHost undoes what a crashed run left on the host, a server's where a server
// runs, and a device's. It also removes the kill switch, which a crash and a stop
// leave on purpose. Each part is tried whatever failed before, though a step that
// fails within the server's stops the server's steps after it. It returns what
// the server's part undid (a device's can't tell). The caller holds the host's
// agent lock, so no running agent's state is taken.
func (p Platform) ClearHost() ([]string, error) {
	parts := p.clearHost()
	var undone []string
	var device, server []error
	for _, part := range parts {
		undone = append(undone, part.Undone...)
		if part.Err == nil {
			continue
		}
		err := fmt.Errorf("%s: %w", part.What, part.Err)
		if part.server {
			server = append(server, err)
		} else {
			device = append(device, err)
		}
	}
	return undone, errors.Join(append(device, server...)...)
}

// HostPart is how clearing one part of a dead agent's leftovers went. Undone is only
// what a server's part can tell; a nil Err means none of it is left, whether or
// not there was any.
type HostPart struct {
	What string
	// name is a device's part in a HostNotRestoredError.
	name   string
	Undone []string
	Err    error
	server bool
}

func (p Platform) clearHost() []HostPart {
	var parts []HostPart
	if Supported(true) == nil {
		undone, err := supervisor.ClearLeftovers(supervisor.Options{
			NewRoot: func() (netcfg.Configurator, error) { return p.NewConfigurator(netcfg.OwnerSupervisor) },
		})
		parts = append(parts, HostPart{What: "a server's leftovers (the spaces' veths, the forwarding its supervisor turned on, its nftables tables)",
			Undone: undone, Err: err, server: true})
	}
	return append(parts, p.clearDevice()...)
}

func (p Platform) clearDevice() []HostPart {
	return []HostPart{
		{name: "routes", What: "the route table's routes and policy rules, and its IPv6 leak guard", Err: p.clearRouteTable()},
		{name: "overlay_routes", What: "the overlay's routes", Err: p.clearOverlay()},
		{name: "dns", What: "the OS's resolver configuration (what a crashed run changed, put back)", Err: p.RestoreDNS()},
		{name: "kill_switch", What: "the kill switch (" + firewall.KillSwitchPlace + ")", Err: p.removeKillSwitch()},
		{name: "programs", What: "the way around it of the transports' programs", Err: p.PassUsers(nil)},
	}
}

func partsLeft(parts []HostPart) bool {
	for _, p := range parts {
		if p.Err != nil {
			return true
		}
	}
	return false
}

func (h DeviceHost) removeKillSwitch() error {
	if h.NewKillSwitch == nil {
		return nil
	}
	ks := h.NewKillSwitch()
	if ks == nil {
		return nil
	}
	return ks.Close()
}

func (h DeviceHost) clearNetwork(log *slog.Logger) {
	if err := h.clearRouting(); err != nil {
		log.Warn("removing a previous run's routes failed", "err", err)
	}
}

// clearRouting clears route-table enforcement's routes first (its rejects outlive
// the TUN), then the overlay's (on macOS they go with the utun, but stay in the
// overlay's record).
func (h DeviceHost) clearRouting() error {
	var errs []error
	if err := h.clearRouteTable(); err != nil {
		errs = append(errs, fmt.Errorf("%v: %w", netcfg.OwnerRouteTable, err))
	}
	if err := h.clearOverlay(); err != nil {
		errs = append(errs, fmt.Errorf("%v: %w", netcfg.OwnerOverlay, err))
	}
	return errors.Join(errs...)
}

// Nothing to remove where the OS has no adapter for it.
func (h DeviceHost) clearRouteTable() error {
	if err := h.ClearRouteTable(h.NewGuard()); err != nil && !errors.Is(err, errors.ErrUnsupported) {
		return err
	}
	return nil
}

// Nothing to remove where the OS has no adapter for it.
func (h DeviceHost) clearOverlay() error {
	if err := h.ClearConfig(netcfg.OwnerOverlay); err != nil && !errors.Is(err, errors.ErrUnsupported) {
		return err
	}
	return nil
}
