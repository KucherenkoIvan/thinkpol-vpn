package ifbind

import (
	"errors"
	"fmt"
	"net"

	"golang.org/x/sys/windows"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

const (
	ipUnicastIf   = 31 // IP_UNICAST_IF
	ipv6UnicastIf = 31 // IPV6_UNICAST_IF
)

// bind has Windows look routes up on the interface alone for what the socket
// sends to one address.
func bind(fd int, ipv6 bool, ifc Interface) error {
	index := ifc.Index
	if index == 0 {
		if ifc.Name == "" {
			return errors.New("ifbind: no interface")
		}
		i, err := net.InterfaceByName(ifc.Name)
		if err != nil {
			return fmt.Errorf("ifbind: %w", winhost.Err("GetAdaptersAddresses "+ifc.Name, err))
		}
		index = i.Index
	}
	level, option, value, name := windows.IPPROTO_IP, ipUnicastIf, unicastIf4(index), "IP_UNICAST_IF"
	if ipv6 {
		level, option, value, name = windows.IPPROTO_IPV6, ipv6UnicastIf, index, "IPV6_UNICAST_IF"
	}
	if err := windows.SetsockoptInt(windows.Handle(fd), level, option, value); err != nil {
		return fmt.Errorf("ifbind: %w", winhost.Err(fmt.Sprintf("setsockopt %s %d", name, index), err))
	}
	return nil
}
