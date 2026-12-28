//go:build unix

package apisocket

import (
	"context"
	"net"
)

// Dial doesn't look who serves the socket: its directory lets nobody else.
func Dial(ctx context.Context, path string) (net.Conn, error) {
	return new(net.Dialer).DialContext(ctx, "unix", path)
}
