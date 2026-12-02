//go:build !linux && !darwin

package transport

import "net"

// SetTCPNotSentLowat sets nothing here, and says so (false): Windows has
// no TCP_NOTSENT_LOWAT,
// and the BSDs and other systems this builds for aren't measured.
// Windows' nearest controls are SO_SNDBUF, which caps the bytes in flight
// too and so the rate at a long round trip, and the ideal send backlog
// (SIO_IDEAL_SEND_BACKLOG_QUERY), which says how much to keep queued to
// fill the path, not how little.
func SetTCPNotSentLowat(net.Conn, int) (bool, error) { return false, nil }

// TCPNotSentLowat reads nothing here. It exists for tests.
func TCPNotSentLowat(net.Conn) (int, bool) { return 0, false }
