//go:build !darwin

package reality

import "net"

// unsentGate is macOS's: Linux's socket stops a write at the bound itself, and
// elsewhere nothing sets one.
type unsentGate struct{}

func newUnsentGate(net.Conn) (unsentGate, error) { return unsentGate{}, nil }
func (unsentGate) wait()                         {}
func (unsentGate) close()                        {}
