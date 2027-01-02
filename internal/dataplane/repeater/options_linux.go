//go:build linux && !android

package repeater

import "golang.org/x/sys/unix"

const Supported = true

// setOptions: a socket of protocol 255 takes whole packets here without being told to.
func setOptions(fd uintptr, ipv6 bool, _ int) error {
	if ipv6 {
		return unix.SetsockoptInt(int(fd), unix.IPPROTO_IPV6, unix.IPV6_MULTICAST_LOOP, 0)
	}
	return unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_MULTICAST_LOOP, 0)
}
