package repeater

import (
	"errors"
	"math/bits"

	"golang.org/x/sys/windows"
)

const Supported = true

const hdrIncl = 2 // IP_HDRINCL and IPV6_HDRINCL

// setOptions names the adapter for groups too: package ifbind's option is for the rest.
func setOptions(fd uintptr, ipv6 bool, index int) error {
	s := windows.Handle(fd)
	if ipv6 {
		return errors.Join(windows.SetsockoptInt(s, windows.IPPROTO_IPV6, hdrIncl, 1),
			windows.SetsockoptInt(s, windows.IPPROTO_IPV6, windows.IPV6_MULTICAST_IF, index))
	}
	return errors.Join(windows.SetsockoptInt(s, windows.IPPROTO_IP, hdrIncl, 1),
		windows.SetsockoptInt(s, windows.IPPROTO_IP, windows.IP_MULTICAST_IF, int(int32(bits.ReverseBytes32(uint32(index))))))
}
