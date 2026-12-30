//go:build unix

package apisocket

import (
	"context"
	"net"
)

// Dial connects to the service that listens at path, as [Default] names it. The caller closes
// the connection. ctx bounds the dialing alone.
//
// On Windows Dial also checks on every connection that the pipe belongs to the administrators,
// and returns an error if another program has taken its name. Elsewhere it makes no such
// check: the socket's directory keeps others out, so name only a path in a directory that
// nobody but root can write to.
func Dial(ctx context.Context, path string) (net.Conn, error) {
	return new(net.Dialer).DialContext(ctx, "unix", path)
}
