// Package linksettings has the names, sizes and checks of the settings of a link between two
// machines of a thinkpol VPN.
//
// A link carries the VPN's WireGuard packets from one machine to the next. A transport is how
// it does so on the wire, and there are three built in:
//
//   - [UDP]: encrypted datagrams;
//   - [Reality]: a TCP connection with a TLS handshake;
//   - [P2P]: datagrams between two machines behind home routers, with no server between them.
//     It has no address: the two find each other.
//
// The settings of every link are in the VPN's signed configuration, its map. The program that
// builds the map checks them here before it signs, and each end checks them again before it
// uses them. In the map a link has, besides its transport's name, up to four parts:
//
//   - an endpoint: the IP address and port that the dialing end connects to;
//   - a credential: the secret that the dialing end proves it may connect with;
//   - a verifier: what the listening end checks the credential by. The built-in transports are
//     symmetric, so it is the same bytes;
//   - settings: bytes that only the transport reads. For udp and reality they are a protocol
//     buffer of this module's package proto/gen/thinkpol/transport/v1, for p2p they are what
//     [P2PSettings] returns.
//
// Use the package to build such a configuration or to check a part of one. It opens no
// connection, and to run a link you need the whole program. Transports that come as plugins
// have rules of their own, unknown here.
//
// The checks of reality return an error that wraps [ErrReality]. The other errors have no type.
// An error may quote an address or a length, never a secret. The package keeps no state, and
// its functions may be called from several goroutines.
//
//archcheck:ports-only tpol-admin imports it too
//archcheck:domain-may-import a transport's name is how the map tells a p2p link from another
package linksettings
