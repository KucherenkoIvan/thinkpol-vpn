//go:build (!linux && !darwin) || android

package main

import (
	"context"
	"runtime"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
)

// newKillSwitch: not implemented here yet.
func newKillSwitch() agent.KillSwitch { return nil }

func inspectKillSwitch(context.Context) firewall.KillSwitchReport {
	return firewall.KillSwitchReport{Unreadable: "no kill switch on " + runtime.GOOS}
}
