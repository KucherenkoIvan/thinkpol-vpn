// Package gate is the process that reads what strangers send to a node's public
// ports (docs/design/nodes.md "Processes"): `thinkpol gate`, started by the
// supervisor, or on a member's machine by the one process there, which does the
// supervisor's part of what follows and a worker's, as a user of its own, with no capability, no environment and two
// descriptors: the socket its orders come by, and a pipe for its answers, which so
// carry no descriptor to the supervisor ([ipc.Conn.SendOnly]).
//
// The gate may be taken over by what it reads. So it is told no more than checking a
// credential takes (udp's link secrets; reality's short ids and private key), its
// process may do no more than it has to (no new privileges, bounded memory and threads,
// and the supervisor's firewall: package supervisor, "The gate"), and what it says is
// checked as a stranger's by the supervisor and the workers.
//
// # Orders
//
// The supervisor sends the start with the listeners' transports' options,
// every space's inbound links, and the public listeners, each with its socket, bound and
// not listening yet; links come again whenever they change, and the ends of a new pair
// of sockets for each worker that starts. The listeners never change: others get a new
// gate. A listener whose site can't be checked keeps its socket, refusing connections,
// and is tried again every 3 to 7 s; the gate says each time whether it serves. Asked for its
// counters it answers, which also says that it lives, and sends each worker its own
// space's. It ends with the supervisor's end of the socket.
//
// # Listeners
//
// Each transport has one router ([transport.PacketRouter], [transport.StreamRouter]),
// shared by all its listeners, so what was seen on one is a replay on another. It
// checks against the spaces' inbound links, merged, each stamped with the space it was
// listed under, never what a map says. Two links sharing a secret, in one space or two,
// are both refused rather than one guessed. Whatever doesn't authenticate, is stale or
// replayed, or belongs to a space not served any more gets the transport's camouflage
// and never reaches a worker.
//
// # Datagrams
//
// What authenticates goes to its space's worker, untouched, without blocking: a full
// socket drops it, so a stuck worker costs its own space alone. The worker decrypts and
// filters again. Datagrams that already wait at the public socket are read together
// ([transport.BatchConn]), each is judged alone, and neighbours of one space go to its
// worker as one message; replies come back and leave the same way. Nothing waits for
// more to come. A message holds one space's datagrams only, and a full socket drops it
// whole.
//
// A worker's replies leave through the public socket they name, but only to an address
// that one of the space's own authenticated, fresh, non-replayed datagrams came from,
// through that listener, in the last 11 minutes. Each link keeps its latest 8, a new one
// evicting that link's oldest. So a worker can answer its peers, never use the node's
// public address to reach anyone else.
//
// # Streams
//
// A stream listener reads the start of each connection and decides it. One that
// authenticates goes to its space's worker as a descriptor, with what was already read
// and, for reality, the connection to the target dialled at accept; nothing of it passes
// through the gate afterwards. The rest the listener turns away itself, to its
// transport's camouflage, so a prober meets the target's timing.
//
// Two bounds hold what a listener costs. The gate's: at most 1024 connections per
// listener in their routing work, until the listener says that one only waits for its
// dialer's bytes; past it a connection goes straight to the camouflage. Each has 10 s to
// show who it is. The transport's own: reality holds at most 1024 connections whose
// hello is being decided and 1024 spliced to the target, and closes what comes past
// either (bound-closed in `thinkpol status`). Neither tells members from strangers
// before the hello (RESIDUAL-RISKS.md RR38).
//
// # What ends with it
//
// Routers, reply addresses and counters live in memory. A new gate refuses every
// datagram and hello sealed before the second it started in; what still gets in is
// RESIDUAL-RISKS.md RR34. It can't answer a member before that member's next datagram.
// A link by reality doesn't notice: its worker holds the connection.
//
//archcheck:ignore package-outside-layers it is a process that the supervisor starts (DESIGN.md "Repository layout")
package gate
