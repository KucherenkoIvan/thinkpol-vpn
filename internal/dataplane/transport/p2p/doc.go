// Package p2p is the transport of two nodes behind NATs. They learn of each
// other through the tunnel, where one already works by another way, then both send, so
// that each one's router takes the other's packets for answers. What runs over the
// way that opens is udp, with a secret made for this one attempt.
//
// Whom it asks for its own address ([Observer]), who carries its request to the far end
// ([Courier]), who opens a port ([Router]) and where it remembers ([Memory]) are its
// ports. The agent gives it their adapters and the order; none is known here.
//
// # An attempt
//
// [Transport.Dial] opens a socket of its own, gathers the addresses it may be
// reached at, and has a courier bring them to the far end with the secret. There
// [Transport.Answer] does the same with a socket of its own, starts a udp listener
// on it whose only peer is the asking one, by that secret, and answers with its
// addresses. Then, a few times a second:
//
//   - the listening end sends to each of the other's addresses, for 10 seconds
//     (udp.Transport.Unasked);
//   - the dialing end asks udp's question ("how do you see me?") at each of the
//     listening end's, and at the first few others that a packet with the secret
//     comes from.
//
// An answered question is a way that works in both directions: the dialing end's
// link goes there. An answer from another address than was asked has that one asked
// too, and waits a little for it: the far end's packets keep open only the way they
// take. The listening end's link is udp's own, which follows a changed
// address. So one router that lets strangers in is enough where the other end's
// address isn't known, or changes with every destination.
//
// The addresses, at most 8, IPv4 only: the one an observer sees, the router's outside
// address with a port it was asked to open, and the machine's own, for two in one house.
//
// Up to 3 observers are asked at a time. One that sees an address the internet can't reach
// (a private one, or a provider's 100.64.0.0/10) is on this side of the router: the address
// is offered too, but the others are still waited for, for a second and a half. Once
// all of a group have answered so, or that time is over, the next group is asked.
//
// # Without a tunnel
//
// [Options].Tunnel carries requests wherever it is ready. Dial tries, in this order:
//
//   - the tunnel, if there is one: for 8 seconds, since a server on the way may lose
//     packets.
//   - the last way, with a tunnel or without: from the port, to the address and with
//     the secret of the last link to that peer, for 5 seconds. The listening end keeps
//     that link's socket for a day after it closed, and sends to where the peer was
//     every 16 to 24 seconds, so that its router goes on letting it in. This finds each
//     other as long as neither end's outside address changed; the dialing end's may,
//     where the other's router lets strangers in. A listening end that is to rest
//     ([Options].Quiet) only keeps the socket, and sends nothing.
//   - once there has been no tunnel for 15 seconds on this network, or at once where none
//     can come ([Options].TunnelMayCome), the other couriers. One
//     that brings no answer counts as none: it is ready once its first link is up, and a
//     relay behind that may have lost the far end.
//     A Dial in the second half of that time waits for its end. They take longer, so
//     Dial may last 30 seconds then ([Transport.DialTimeout]).
//
// Both ends' last ways are in [Options].Memory, so a restart doesn't end them. A way is
// used for a day after its link closed; the dialing end counts from its next Dial. The
// listening end forgets it then, or as soon as the peer has no p2p link in the map. The
// dialing end forgets it at the first Dial after that day, or with the next change or
// start: a node that doesn't dial keeps it longer.
// A place's way is remembered in the process alone, and goes on as the way of the node that
// its machine becomes: from the same port at both ends, by the node's own secret, which the
// listening end has from its table and the dialing end is told ([Transport.HandOver]). The
// join link's secret opens nothing there.
//
// The secret stays the same on a remembered way, as it does for a link's life: udp
// seals every packet afresh, and refuses replays from before a restart.
//
// # The router
//
// The machine's own gateway is asked by UPnP IGD to open the socket's port, for an
// hour at a time, or without an end where it takes only that. The port is closed
// just after the socket, if the process and the network are still there
// (RESIDUAL-RISKS.md RR103). Only what is at the gateway's address is believed, and
// redirects aren't followed. A router that didn't answer is asked again at the next
// attempt, ten seconds later at the earliest.
//
// # Bounds
//
//   - To the far end's addresses the socket writes only once [Options].Allow let it,
//     those that prove the secret from elsewhere too: 12 in a socket's life. A link
//     whose far end moved more often dies, and is dialed again.
//   - The listening end takes only a peer that has a link in its table, 10 requests
//     in 10 minutes, and has two sockets per peer: a new request closes the attempt
//     before it, and its link, once open, the link or last way before it. The link ends when the peer leaves the table.
//   - A way that failed (the tunnel, the last way, each other courier) isn't tried
//     again for 10 seconds and then twice as long each time, up to half an hour, until
//     another opens or [Options].Network changes. By the tunnel, a question that the far
//     end refused or didn't answer is asked again at least every 2 minutes:
//     that end may only have been off, or on an older map. While a link by
//     another endpoint carries, the path layer dials this one more rarely (its "Switching").
//   - Closing the link closes its socket, releases what was allowed, and closes the
//     router's port. So does everything that ends an attempt.
//
// A stranger gets no answer from either end. One on the path can show the listening
// end's packet to the dialing end from addresses of its own during the attempt: it is
// then asked there, a few times a second at each, and can use up the addresses, so
// that no way opens; or, where both routers let it in, pass the question and the
// answer on and have the link go through itself (RR35).
package p2p
