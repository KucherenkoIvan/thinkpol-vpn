package blobs

import "syscall"

// bindTo binds nothing on Android: an app holds no CAP_NET_RAW for
// SO_BINDTODEVICE, and needs none. VpnService routes the app's own sockets into
// the tunnel unless it protects them; a listener's is on the overlay's address, and
// what comes to it from elsewhere is no peer's (admit).
func bindTo(string) func(network, address string, c syscall.RawConn) error { return nil }
