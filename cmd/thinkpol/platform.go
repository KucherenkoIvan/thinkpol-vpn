package main

import (
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/engine"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/learned"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/repeater"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/tun"
)

// platform is wiring only: every field is a reference to an existing
// function, except the periods a lab node may shorten.
func platform() agent.Platform {
	return agent.Platform{
		Host: agent.Host{
			WorkerHost: agent.WorkerHost{
				Namespace:  host.Namespace{NewConfigurator: netcfg.New, NewTUN: tun.Create},
				Transports: agent.Transports,
			},
			Device: host.Device{
				NewGuard:          newGuard,
				NewRouteTable:     newRouteTable,
				NewRepeater:       newRepeater,
				ClearConfig:       netcfg.Clear,
				ClearRouteTable:   routetable.Clear,
				SetSystemDNS:      dns.SetSystem,
				RestoreDNS:        dns.RestoreSystem,
				SystemUpstreams:   dns.SystemUpstreams,
				Subnets:           netcfg.InterfaceSubnets,
				NewKillSwitch:     newKillSwitch,
				PassUsers:         firewall.PassUsers,
				LetIn:             firewall.LetIn,
				ClearSites:        clearSites,
				KillSwitchReapply: labKillSwitchReapply(os.Getenv),
				LinksMarked:       host.LinksMarked,
				LinksNeedRoutes:   host.LinksNeedRoutes,
			},
		},
		LockHost:      agent.HostLock,
		ConnectRecord: agent.HostConnectRecord(),
		Ways: engine.DeviceWays{Control: host.PhysicalControl, Physical: host.PhysicalNetwork, Attached: learned.Attached,
			Awaited: !host.LinksMarked},
		Inspect: agent.Inspector{
			Interface:  netcfg.InspectInterface,
			Routes:     netcfg.Inspect,
			Guard:      inspectGuard,
			KillSwitch: inspectKillSwitch,
			DNS:        dns.Inspect,
			DropIns:    service.HostDropIns,
			Service:    service.HostService,
		},
	}
}

// runPlatform is platform with the lab setting that can be refused, which
// only the commands running a data plane read.
func runPlatform() (agent.Platform, error) {
	p := platform()
	var err error
	p.MapPoll, err = labMapPoll(os.Getenv)
	return p, err
}

// labMapPoll is zero (the agent's own period) outside a lab node or unset. In
// a lab node a bad value is refused, so no test waits on a period it didn't
// set.
func labMapPoll(getenv func(string) string) (time.Duration, error) {
	v := getenv("THINKPOL_LAB_MAP_POLL")
	if getenv("THINKPOL_LAB") != "1" || v == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 100*time.Millisecond || d > time.Hour {
		return 0, fmt.Errorf("THINKPOL_LAB_MAP_POLL=%q: want a duration from 100ms to 1h", v)
	}
	return d, nil
}

func newRouteTable(log *slog.Logger, guard routetable.Guard) (host.RouteTable, error) {
	return routetable.New(guard, log)
}

// newRepeater returns nil where the OS has none.
func newRepeater(log *slog.Logger) dataplane.Repeater {
	if !repeater.Supported {
		return nil
	}
	return repeater.New(host.Repeater(log))
}

// labKillSwitchReapply shortens the re-apply period, and the direct
// destinations' expiry with it, for the lab. Zero is the default. The bound
// divides because three times a duration of about 854,000 h or more wraps
// negative.
func labKillSwitchReapply(getenv func(string) string) time.Duration {
	if getenv("THINKPOL_LAB") != "1" {
		return 0
	}
	d, err := time.ParseDuration(getenv("THINKPOL_LAB_KILL_SWITCH_REAPPLY"))
	if err != nil || d < time.Second || d >= firewall.DirectTimeout/3 {
		return 0
	}
	return d
}
