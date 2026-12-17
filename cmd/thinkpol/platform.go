package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/tun"
)

// platform builds what a node needs of its host, per OS: one data plane's
// Host, and what touches the host outside one. Wiring only: every field
// is a reference to an existing function, but for the kill switch's
// re-apply period and the overlay MTU's raise hold in a lab node
// (labKillSwitchReapply, labMTURaiseHold).
func platform() agent.Platform {
	return agent.Platform{
		Host: agent.Host{
			WorkerHost: agent.WorkerHost{
				NewConfigurator: netcfg.New,
				NewTUN:          tun.Create,
				Transports:      agent.Transports,
			},
			DeviceHost: agent.DeviceHost{
				NewGuard:          newGuard,
				NewRouteTable:     newRouteTable,
				ClearConfig:       netcfg.Clear,
				ClearRouteTable:   routetable.Clear,
				SetSystemDNS:      dns.SetSystem,
				SystemUpstreams:   dns.SystemUpstreams,
				NewKillSwitch:     newKillSwitch,
				KillSwitchReapply: labKillSwitchReapply(os.Getenv),
				MTURaiseHold:      labMTURaiseHold(os.Getenv),
			},
		},
		LockHost:      agent.HostLock,
		RestoreDNS:    dns.RestoreSystem,
		ConnectRecord: agent.HostConnectRecord(),
		Inspect: agent.Inspector{
			Interface:  netcfg.InspectInterface,
			Routes:     netcfg.Inspect,
			Guard:      inspectGuard,
			KillSwitch: inspectKillSwitch,
			DNS:        dns.Inspect,
			DropIns:    service.HostDropIns,
		},
	}
}

// runPlatform is platform with the lab's path queue and map poll
// (labPathLegacyQueue, labMapPoll): what up and worker run a data plane
// with.
func runPlatform() (agent.Platform, error) {
	p := platform()
	var queueErr, pollErr error
	p.PathLegacyQueue, queueErr = labPathLegacyQueue(os.Getenv)
	p.MapPoll, pollErr = labMapPoll(os.Getenv)
	return p, errors.Join(queueErr, pollErr)
}

// labMapPoll is how often a lab node (THINKPOL_LAB=1) checks its map file:
// THINKPOL_LAB_MAP_POLL, a duration from 100 ms to 1 h, which the lab's
// tests set to see a map taken soon, or only at a SIGHUP. Zero, the
// agent's own period, anywhere else or unset; in a lab node any other
// value is refused, so no test waits on a period it didn't set.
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

// newRouteTable takes route-table enforcement, with its leak guard
// (nil: none), in the route table's own argument order.
func newRouteTable(log *slog.Logger, guard routetable.Guard) (agent.RouteEnforcer, error) {
	return routetable.New(guard, log)
}

// labMTURaiseHold is the overlay MTU's raise hold in a lab node
// (THINKPOL_LAB=1): THINKPOL_LAB_MTU_RAISE_HOLD, a duration from 100 ms to
// under dataplane.DefaultMTURaiseHold, which the lab's return to a
// preferred endpoint sets to keep its wait short. Zero, the default,
// anywhere else and for any other value.
func labMTURaiseHold(getenv func(string) string) time.Duration {
	if getenv("THINKPOL_LAB") != "1" {
		return 0
	}
	d, err := time.ParseDuration(getenv("THINKPOL_LAB_MTU_RAISE_HOLD"))
	if err != nil || d < 100*time.Millisecond || d >= dataplane.DefaultMTURaiseHold {
		return 0
	}
	return d
}

// labKillSwitchReapply is the kill switch's re-apply period in a lab node
// (THINKPOL_LAB=1): THINKPOL_LAB_KILL_SWITCH_REAPPLY, a duration from 1 s
// to under the agent's default of a third of firewall.DirectTimeout,
// which the lab's kill-switch test sets to run the re-apply tick, and the
// agent the direct destinations' expiry with it, in seconds. Zero, the
// defaults, anywhere else and for any other value. The bound divides:
// three times a duration of about 854,000 h or more wraps negative.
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

// labPathLegacyQueue is the path layer's legacy link queue in a lab node
// (THINKPOL_LAB=1): THINKPOL_LAB_PATH_LEGACY_QUEUE, a number of packets
// from 1 to 65536, which the lab's send-queue test sets for its baseline,
// the queue as it was before the WireGuard control lane and CoDel
// (path.Options.LegacyQueue). Zero, the product's queue, anywhere else or
// unset; in a lab node any other value is refused, so a baseline never
// silently runs the product's queue.
func labPathLegacyQueue(getenv func(string) string) (int, error) {
	v := getenv("THINKPOL_LAB_PATH_LEGACY_QUEUE")
	if getenv("THINKPOL_LAB") != "1" || v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 1<<16 {
		return 0, fmt.Errorf("THINKPOL_LAB_PATH_LEGACY_QUEUE=%q: want a number of packets from 1 to 65536", v)
	}
	return n, nil
}
