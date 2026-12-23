//go:build (!linux && !darwin && !windows) || android

package dns

import (
	"fmt"
	"net/netip"
	"runtime"
)

func SetSystem(SystemConfig) (System, error) {
	return nil, fmt.Errorf("dns: system resolver configuration not on %s yet", runtime.GOOS)
}

func RestoreSystem() error { return nil }

func SystemUpstreams([]netip.Addr) ([]netip.Addr, error) {
	return nil, fmt.Errorf("dns: system resolvers not known on %s yet", runtime.GOOS)
}
