//go:build (linux && !android) || darwin || windows

package main

import (
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

func newGuard() routetable.Guard { return firewall.NewIPv6Guard() }

func newKillSwitch() host.Firewall { return firewall.NewKillSwitch() }

var (
	inspectGuard      = firewall.InspectIPv6Guard
	inspectKillSwitch = firewall.InspectKillSwitch
)
