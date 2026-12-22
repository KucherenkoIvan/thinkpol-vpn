//go:build !linux && !darwin

package transport

import "net"

// SetTCPNotSentLowat sets nothing: Windows has no TCP_NOTSENT_LOWAT, and the
// BSDs aren't measured. Windows' SO_SNDBUF caps the bytes in flight too, and so
// the rate at a long round trip; its ideal send backlog says how much to queue
// to fill the path, not how little.
func SetTCPNotSentLowat(net.Conn, int) (bool, error) { return false, nil }

func TCPNotSentLowat(net.Conn) (int, bool) { return 0, false }
