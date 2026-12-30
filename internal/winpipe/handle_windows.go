package winpipe

import (
	"errors"
	"net"

	"golang.org/x/sys/windows"
)

func Handle(conn net.Conn) (windows.Handle, error) {
	c, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return 0, errors.New("not a named pipe connection")
	}
	return windows.Handle(c.Fd()), nil
}
