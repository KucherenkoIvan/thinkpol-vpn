// Package tun creates the overlay interface, the one real TUN of a node's
// data plane (wireguard-go/tun): the router reads and writes it, and the
// WireGuard devices only ever see the router's virtual TUNs. Addresses, MTU
// and routes are netcfg's (OwnerOverlay).
//
// The agent creates the TUN (its Host's NewTUN) and hands it to the
// engine, whose own files never import this package. The TUN's link
// events reach the engine through the router: Linux drops a TUN's IPv6
// addresses when its link goes down, so the engine re-applies the
// addresses and MTU when the link comes up again (see package dataplane).
//
// Desktop and server Linux (linux && !android) and macOS (utun) are
// implemented. On Android, whose TUN comes from VpnService, Create returns
// ErrUnsupported. The package is desktop-only: the Android build check
// leaves it out.
//
// Windows' is Wintun, whose DLL the binary carries: make build-windows
// fetches it by its pinned hash and sets the tag wintun_embed. Without the
// tag Create returns ErrNoWintun. Create writes the DLL beside the binary
// when it isn't there as built in, and refuses a folder others can change
// (package trusteddir): whoever could swap the DLL would run as an
// administrator. The adapter's GUID comes from its name
// ([netcfg.AdapterGUID]), so Windows keeps its settings from run to run and
// nothing takes another program's adapter for ours; a name another
// program's adapter has is refused, since Wintun would rename that one.
// The adapter goes with the process, a crash included. Its interface metric
// is 0, so no foreign route to a node's address wins over ours, at the price
// of the local network's multicast (RR100), and it looks for no duplicate address and no
// router.
//
// Windows gives the adapter's network the Public profile, whose firewall
// rules drop every connection another node starts, so at each Create a
// background step sets it to Private; the log says how that went. The
// category opens nothing by itself: ping and ssh to the machine need rules
// that allow them on Private.
//
// DefaultName is per OS: "thinkpol0" on Linux; "thinkpol" on Windows; on
// macOS "utun", which has the kernel pick the next free utunN, so callers
// take the TUN's name from Device.Name once it exists.
package tun
