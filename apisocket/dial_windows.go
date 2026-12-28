package apisocket

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// Dial checks on every connection that an administrator or SYSTEM made the
// pipe. The server may learn who the client is, not act as it.
func Dial(ctx context.Context, path string) (net.Conn, error) {
	conn, err := winio.DialPipeAccessImpLevel(ctx, path, PipeClientRights, winio.PipeImpLevelIdentification)
	if err != nil {
		return nil, err
	}
	if err := checkOwner(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func checkOwner(conn net.Conn) error {
	h, err := PipeHandle(conn)
	if err != nil {
		return err
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("reading the pipe's owner: %w", err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return fmt.Errorf("reading the pipe's owner: %w", err)
	}
	if owner.String() != Administrators {
		return fmt.Errorf("the pipe is %s's, not the administrators': it isn't the thinkpol service's", owner)
	}
	return nil
}

func PipeHandle(conn net.Conn) (windows.Handle, error) {
	c, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return 0, errors.New("not a named pipe connection")
	}
	return windows.Handle(c.Fd()), nil
}
