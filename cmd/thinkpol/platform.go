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

// platform is wiring only: every field is a reference to an existing
// function, except the periods a lab node may shorten.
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

// runPlatform is platform with the lab settings that can be refused, which
// only the commands running a data plane read.
func runPlatform() (agent.Platform, error) {
	p := platform()
	var queueErr, pollErr error
	p.PathLegacyQueue, queueErr = labPathLegacyQueue(os.Getenv)
	p.MapPoll, pollErr = labMapPoll(os.Getenv)
	return p, errors.Join(queueErr, pollErr)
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

func newRouteTable(log *slog.Logger, guard routetable.Guard) (agent.RouteEnforcer, error) {
	return routetable.New(guard, log)
}

// labMTURaiseHold shortens the raise hold for the lab's return to a preferred
// endpoint. Zero is the default.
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

// labPathLegacyQueue sets the lab's send-queue baseline: the queue without
// the WireGuard control lane and CoDel (path.Options.LegacyQueue). Zero is
// the product's queue. In a lab node a bad value is refused, so a baseline
// never silently runs the product's queue.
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
