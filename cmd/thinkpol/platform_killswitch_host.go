//go:build (linux && !android) || darwin

package main

import (
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
)

func newKillSwitch() agent.KillSwitch { return firewall.NewKillSwitch() }

var inspectKillSwitch = firewall.InspectKillSwitch
