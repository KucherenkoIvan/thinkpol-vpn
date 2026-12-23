//go:build (!linux && !darwin && !windows) || android

package dns

import (
	"context"
	"runtime"
)

func Inspect(context.Context) HostReport {
	return HostReport{Sources: []HostSource{{Name: runtime.GOOS, Unreadable: "the resolvers aren't read on " + runtime.GOOS}}}
}
