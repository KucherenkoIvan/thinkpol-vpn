package ifbind

import (
	"errors"
	"math/bits"
	"syscall"
)

// Interface is bound by name on Linux; elsewhere by index, looked up by name when
// Index is zero.
type Interface struct {
	Name  string
	Index int
}

// Control is a socket Control (net.Dialer.Control, net.ListenConfig.Control). pick
// is called per socket, so a binding can follow an interface that changes (the
// physical one, when the network changes).
func Control(pick func(ipv6 bool) (Interface, error)) func(network, address string, c syscall.RawConn) error {
	return func(network, _ string, c syscall.RawConn) error {
		ipv6, err := isIPv6(network)
		if err != nil {
			return err
		}
		ifc, err := pick(ipv6)
		if err != nil {
			return err
		}
		var serr error
		if err := c.Control(func(fd uintptr) { serr = bind(int(fd), ipv6, ifc) }); err != nil {
			return err
		}
		return serr
	}
}

func ByName(name string) func(network, address string, c syscall.RawConn) error {
	return Control(func(bool) (Interface, error) { return Interface{Name: name}, nil })
}

// The net package passes a Control "tcp4", "udp6" and so on, never "tcp" or "udp".
func isIPv6(network string) (bool, error) {
	if network == "" {
		return false, errors.New("ifbind: no network")
	}
	switch network[len(network)-1] {
	case '4':
		return false, nil
	case '6':
		return true, nil
	}
	return false, errors.New("ifbind: network " + network + " has no address family")
}

// unicastIf4 is an index as Windows' IP_UNICAST_IF wants it, in network byte
// order; IPV6_UNICAST_IF takes it as it is.
func unicastIf4(index int) int { return int(int32(bits.ReverseBytes32(uint32(index)))) }
