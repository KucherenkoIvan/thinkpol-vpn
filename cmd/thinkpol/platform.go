package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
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
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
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

// runPlatform is platform with the lab's path queue
// (labPathLegacyQueue): what up and worker run a data plane with.
func runPlatform() (agent.Platform, error) {
	p := platform()
	n, err := labPathLegacyQueue(os.Getenv)
	p.PathLegacyQueue = n
	return p, err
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

// labRealityCoalesce sets reality's option coalesce in cfg, and returns
// what it set, on a lab node (THINKPOL_LAB=1) whose
// THINKPOL_LAB_REALITY_COALESCE is "on" or "off"; a server's workers get
// it with the rest of cfg's transport options. Anywhere else, or unset, it
// changes nothing; in a lab node any other value is refused, so an arm
// never silently runs the other's writer. up warns when it is set, and a
// coalescing link's diag shows records_at_cap: a node outside the lab
// can't run with it unnoticed.
func labRealityCoalesce(getenv func(string) string, cfg *agent.Config) (string, error) {
	v := getenv("THINKPOL_LAB_REALITY_COALESCE")
	if getenv("THINKPOL_LAB") != "1" || v == "" {
		return "", nil
	}
	if v != "on" && v != "off" {
		return "", fmt.Errorf("THINKPOL_LAB_REALITY_COALESCE=%q: want on or off", v)
	}
	options := map[string]json.RawMessage{}
	if raw := cfg.TransportOptions[reality.Name]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &options); err != nil {
			return "", fmt.Errorf("reality's options: %w", err)
		}
	}
	options["coalesce"] = json.RawMessage(strconv.FormatBool(v == "on"))
	raw, err := json.Marshal(options)
	if err != nil {
		return "", err
	}
	all := maps.Clone(cfg.TransportOptions)
	if all == nil {
		all = map[string]json.RawMessage{}
	}
	all[reality.Name] = raw
	cfg.TransportOptions = all
	return v, nil
}
