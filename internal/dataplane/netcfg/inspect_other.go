//go:build (!linux && !darwin && !windows) || android

package netcfg

import "runtime"

func Inspect() Inspection {
	reason := "netcfg has no adapter on " + runtime.GOOS
	return Inspection{RoutesUnreadable: reason, RulesUnreadable: reason}
}
