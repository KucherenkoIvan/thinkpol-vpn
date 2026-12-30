// Package engine binds the agent's data plane to [dataplane.Engine]: one engine per start on
// the TUN, routes and resolver that a [Network] opens, its listeners, p2p links and lists,
// and the loop that runs the node. It also asks at a server for a machine in no space
// ([JoinServer]), with an engine for the first map alone.
//
// # P2P links
//
// [P2P] binds the p2p transport's ports to their adapters: a socket; who can tell it
// its public address (the space's servers, or where none of them can, the map's STUN
// servers); who takes its question to the far end (package blobs while a path to it is up, else package
// meeting at the map's Nostr relays); the network's gateway; what it remembers (a file, a
// worker's by its supervisor); and leave to send to the addresses it learned. On a
// server the supervisor gives leave. A device checks them by the same rules (package
// learned) and binds the socket to the physical network, as it does the links' (package
// routetable, "The links' sockets"). On Linux the kill switch and the routes know the socket by
// the links' mark, on Windows by the program; on macOS the [Plane] first has a scoped
// route and the kill switch's rule in place for each address, and leave waits for them.
// With the kill switch on and local network off the router isn't asked for a port.
//
// The far end is a server or another device. A device whose map lets a peer in over
// p2p listens on its overlay addresses for that one question (package blobs), and
// answers with a socket held as tightly as the one it dials with. Between two that let
// nobody in the link is there only while there is traffic (package path, "Links on
// demand"), and nothing is sent to keep its last way open. A device with ingress on keeps
// its links and its last ways open, as a server does. What it relays goes from link to link
// (package path) and never comes to its TUN, so neither the OS nor its firewall sees it.
//
// The STUN servers and Nostr relays are reached by the physical network too, and only at the
// addresses the map has; a node without a p2p link has none. A device turns to
// the relays when it dials and has no tunnel, but looks for no device without ingress at
// the meeting place: none listens there. A server, and a device with ingress on, listens
// there while a peer that may open a p2p link to it is missing (p2pPlan.missing), and a minute longer.
//
// A place in the map of a node with ingress on is a peer to p2p as well, while the engine
// has it open ([dataplane.Engine.OpenPlaces]): both ends know it by the join link's
// secret, whose WireGuard key names and seals its notes, and the link opens with that
// secret, so all it leads to is the place. [JoinServer] is the asking end. For the first
// map and as a node it goes on by the same way ([Ways]), with the machine's own keys.
//
// A p2p link's socket may send to the addresses of the device's own networks too, since two in
// one house meet there, but not to the device itself or a broadcast address
// (RESIDUAL-RISKS.md RR105). A server refuses its own networks' addresses.
//
// A neighbour with nothing but a p2p link that is down doesn't count against
// the node's health where its traffic has another path. One that may sleep is in the status
// only while a link to it is up.
package engine
