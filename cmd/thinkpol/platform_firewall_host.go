//go:build (linux && !android) || darwin || windows

package main

import (
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

func newGuard() routetable.Guard { return firewall.NewIPv6Guard() }

func newKillSwitch() agent.KillSwitch { return firewall.NewKillSwitch() }

var (
	inspectGuard      = firewall.InspectIPv6Guard
	inspectKillSwitch = firewall.InspectKillSwitch
)
