package apisocket

import (
	"context"
	"fmt"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/winpipe"
)

// Dial connects to the service that listens at path, as [Default] names it. The caller closes
// the connection. ctx bounds the dialing alone.
//
// On Windows Dial also checks on every connection that the pipe belongs to the administrators,
// and returns an error if another program has taken its name. Elsewhere it makes no such
// check: the socket's directory keeps others out, so name only a path in a directory that
// nobody but root can write to.
func Dial(ctx context.Context, path string) (net.Conn, error) {
	// At this level the server may learn who the client is, not act as it.
	conn, err := winio.DialPipeAccessImpLevel(ctx, path, winpipe.ClientRights, winio.PipeImpLevelIdentification)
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
	h, err := winpipe.Handle(conn)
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
	if owner.String() != winpipe.Administrators {
		return fmt.Errorf("the pipe is %s's, not the administrators': it isn't the thinkpol service's", owner)
	}
	return nil
}
