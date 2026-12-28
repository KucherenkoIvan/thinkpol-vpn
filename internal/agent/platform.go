package agent

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/engine"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// Host is what a device's data plane needs of its network stack, per OS.
type Host struct {
	WorkerHost
	host.Device
}

// WorkerHost is what any data plane needs of its network namespace, a server's
// worker's included.
type WorkerHost struct {
	host.Namespace
	Transports func(TransportOptions) (*transport.Registry, error)
	// BlobNet zero is the node's own sockets.
	BlobNet blobs.Net
}

// Platform is what a node needs of its host: one data plane's Host, and what
// touches the host outside one.
type Platform struct {
	Host
	// LockHost's lock is held until the node stops or the process ends.
	LockHost      func() (func(), error)
	ConnectRecord ports.ConnectRecord
	Inspect       Inspector
	// Ways is how a device's p2p links leave.
	Ways engine.DeviceWays
	// SuspendIdleLinks: a machine that runs on a battery, where nobody chose otherwise.
	SuspendIdleLinks bool
	// PicksApps and RoutesSites are usecases.SettingsQuery's.
	PicksApps, RoutesSites bool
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
	server, device := p.clearHost()
	var undone []string
	var errs []error
	for _, part := range append(device, server...) {
		undone = append(undone, part.Undone...)
		if part.Err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", part.What, part.Err))
		}
	}
	return undone, errors.Join(errs...)
}

// HostPart is how clearing one part of a dead agent's leftovers went.
type HostPart = host.Part

// clearHost clears a server's part first.
func (p Platform) clearHost() (server, device []HostPart) {
	if Supported(true) == nil {
		undone, err := supervisor.ClearLeftovers(supervisor.Options{
			NewRoot: func() (netcfg.Configurator, error) { return p.NewConfigurator(netcfg.OwnerSupervisor) },
		})
		server = []HostPart{{What: "a server's leftovers (the spaces' veths, the forwarding its supervisor turned on, its nftables tables)", Undone: undone, Err: err}}
	}
	return server, p.Clear()
}

func partsLeft(parts []HostPart) bool {
	return slices.ContainsFunc(parts, func(p HostPart) bool { return p.Err != nil })
}
