//go:build (!linux && !darwin && !windows) || android

package main

import (
	"context"
	"runtime"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// newGuard: not implemented here yet; the route table enforces routes only.
func newGuard() routetable.Guard { return nil }

func inspectGuard(context.Context) routetable.GuardReport {
	return routetable.GuardReport{Unreadable: "no leak guard on " + runtime.GOOS}
}
