// Package router sits between the overlay interface (the TUN) and the
// WireGuard devices, one per egress (docs/design/overlay.md "Data plane"). It reads every
// packet the TUN hands it, classifies it by destination with a
// longest-prefix match, and queues it on the chosen egress: a virtual
// tun.Device that one WireGuard device reads as its own TUN. Packets a
// WireGuard device writes go straight back to the TUN.
//
// Destinations inside the space's overlay networks are classified by the
// overlay table alone (one route per peer address), before any rule, so a
// rule can never send an overlay address to an exit node; an overlay address no
// peer has is dropped. Everything else is classified by the rules
// (dataplane/rules compiles them into Table.Rules); a route without an
// egress blocks, and a Direct route drops what route tables should have
// kept out of the TUN. Where rules by name decide connections the TUN knows
// which site a packet is for, and has it sent through its chain
// ([Router.Send]), whatever the rules say of its address.
//
// # Local reflection (macOS)
//
// A utun is point-to-point with its own IPv4 address as the peer, so
// macOS routes what it sends to that address into the utun instead of
// delivering it: without help, the node's own processes never reach a
// service on its overlay address, its resolver included
// (docs/design/routing.md "DNS"). With [Table.ReflectLocal] (set on macOS only; elsewhere the OS
// never hands the TUN such packets), the router writes a packet read
// from the TUN whose source and destination are both the node's own
// addresses back into the TUN, and the OS takes it in as its
// own. Anything else for a local address (a
// source injected on the TUN, a peer's address) is never delivered as if
// WireGuard had authenticated it.
//
// macOS can hand the utun such packets with incomplete transport
// checksums, so they are recomputed on the way back ([checksum.Fix]): the
// IPv4 header checksum always, the TCP, UDP or ICMP(v6) checksum when the
// packet is whole. Fragmented IPv4 keeps its transport checksum (its
// header checksum is still fixed); IPv6 with a fragment header is left
// completely unchanged. Reflected packets are written one at a time (a
// TUN with offloads may coalesce a batch in place) and counted
// ([Counters].Reflected, [Counters].ReflectFailed).
//
// # Broadcasts
//
// What this machine's programs send to everybody on the network or to a group is, with
// [Table.Broadcasts], copied to each hearer: an IP packet (RFC 2003, for IPv6 RFC 4213) from
// this node's address in the space to the hearer's, with the program's own packet inside. So
// WireGuard, the relays and the path layer carry it as any other, and a node that isn't told
// of broadcasts drops it. The hearer's programs see the sender's address in the space and
// answer there. The overlay's own last address counts as everybody's.
//
// The destination decides, never the protocol. What isn't carried is one list, each with its
// reason (reachOf): what would change a hearer's network (DHCP, router advertisements,
// routers' own protocols), a packet in a packet, which would get past the list, and questions
// for names, which a member could answer with an address of its choice. The first piece of a
// long IPv4 packet decides for the rest; the last 16 such packets are remembered. IPv6's
// pieces aren't carried, nor is a packet too long for the overlay, as only its sender may cut
// it.
//
// A copy holds the hearer to the same: WireGuard says whose it is, and the packet inside has to
// have that node's address, a broadcast's destination and a place outside the list, or it is
// dropped. It is written to the TUN alone, where the OS gives it to the programs that
// listen; it is never classified, so it can't come to the local network, an exit or another
// node, and nothing heard is sent on.
//
// All copies together take 1 Mbit/s at most, with a second's worth at once, those that are
// sent and those that are heard each: what is beyond is dropped and counted
// ([Counters].OverLimit).
//
// Where the local network is outside the tunnel, the packet also goes there
// ([Broadcasts].Repeat, package repeater), as the OS gives it to the TUN alone. There a
// question for a name does go.
//
// The router owns the TUN: closing it closes the TUN. Of what a WireGuard device writes back
// it looks only for copies of broadcasts: WireGuard already dropped anything whose source its
// peer isn't allowed.
package router
