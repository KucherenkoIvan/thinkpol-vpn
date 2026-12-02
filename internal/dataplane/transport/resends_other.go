//go:build !linux && !darwin

package transport

import "net"

// TCPResends gives nothing here: Windows' SIO_TCP_INFO isn't read yet,
// so links on these systems are never judged by their loss.
func TCPResends(net.Conn) (Resends, bool) { return Resends{}, false }
