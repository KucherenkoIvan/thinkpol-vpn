//go:build !linux && !darwin && !windows

package transport

import "net"

// TCPResends gives nothing: links on these systems are never judged by their
// loss.
func TCPResends(net.Conn) (Resends, bool) { return Resends{}, false }
