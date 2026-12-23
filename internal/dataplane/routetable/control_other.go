//go:build (!linux && !darwin && !windows) || android

package routetable

import "syscall"

// SocketControl is nil where sockets aren't marked: Android's VpnService
// protects them.
func SocketControl() func(network, address string, c syscall.RawConn) error { return nil }
