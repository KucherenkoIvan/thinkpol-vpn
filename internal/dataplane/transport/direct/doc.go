// Package direct is the transport of two machines behind NATs. They learn of each
// other through the tunnel, which already works by another way, then both send, so
// that each one's router takes the other's packets for answers. What runs over the
// way that opens is udp, with a secret made for this one attempt.
//
// # An attempt
//
// [Transport.Dial] opens a socket of its own, gathers the addresses it may be
// reached at, and has [Options].Ask bring them to the far end with the secret. There
// [Transport.Answer] does the same with a socket of its own, starts a udp listener
// on it whose only peer is the asking one, by that secret, and answers with its
// addresses. Then, a few times a second:
//
//   - the listening end sends to each of the other's addresses, for 10 seconds
//     (udp.Transport.Unasked);
//   - the dialing end asks udp's question ("how do you see me?") at each of the
//     listening end's, and at any address that a packet with the secret comes from.
//
// An answered question is a way that works in both directions: the dialing end's
// link goes there. The listening end's link is udp's own, which follows a changed
// address. So one router that lets strangers in is enough where the other end's
// address isn't known, or changes with every destination.
//
// The addresses, at most 8, IPv4 only: the one our own servers see (the same
// question, at up to 3 of their udp listeners), the router's outside address with a
// port it was asked to open, and the machine's own, for two in one house.
//
// # The router
//
// The machine's own gateway is asked by UPnP IGD to open the socket's port, for an
// hour at a time, or without an end where it takes only that. The port is closed
// with the socket; a machine that dies leaves it to the hour, or open. Only what
// is at the gateway's address is believed, redirects aren't followed, and no answer
// is remembered until the network changes.
//
// # Bounds
//
//   - To the far end's addresses the socket writes only once [Options].Allow let it,
//     those that prove the secret from elsewhere too: 12 in a socket's life. A link
//     whose far end moved more often dies, and is dialed again.
//   - The listening end takes only a peer that has a link in its table, 10 requests
//     in 10 minutes, and has one socket per peer: a new request closes what the last
//     one led to. The link ends when the peer leaves the table.
//   - After a failed attempt Dial refuses at once, for a minute and then twice as
//     long each time, up to half an hour, until [Options].Network changes. Without a
//     tunnel to ask by nothing is counted.
//   - Closing the link closes its socket, releases what was allowed, and closes the
//     router's port. So does everything that ends an attempt.
//
// A stranger gets no answer from either end. One that holds a copy of the listening
// end's packet can show it to the dialing end from another address within the
// attempt's seconds, which then asks there and gets no answer.
package direct
