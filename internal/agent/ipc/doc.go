// Package ipc is the protocol between a server's processes: its supervisor,
// a space's worker, and the gate that reads what strangers send (docs/design/server-agent.md "Server agent: one worker per space").
//
// They talk over AF_UNIX SOCK_SEQPACKET sockets, pairs the supervisor makes:
//
//   - a control socket from the supervisor to each worker and to the gate,
//     inherited as a file descriptor (ControlFD = 3). The gate's carries only
//     orders; it answers on a pipe (gate.Said).
//   - two from the gate to each worker, whose ends the supervisor hands to both
//     (KindGate): one for forwarded datagrams both ways, one for the stream
//     handoff and the counters, which so never queue behind bulk data. The gate
//     sends without blocking (Conn.TrySendDatagrams, Conn.TrySend): a slow or
//     stuck worker loses datagrams and connections instead of holding up the
//     gate. The worker sends its replies blocking, which holds up only itself.
//
// SEQPACKET keeps message boundaries, is reliable and ordered, and carries
// file descriptors (SCM_RIGHTS). The sockets have no name, so nothing else
// can connect. Each socket's send and receive buffers are SocketBuffer
// (2 MiB, about a thousand full-size datagrams, forced past the system's
// maximum where the supervisor may), so a burst rides out a worker's
// scheduling delay instead of being dropped. A message is one packet: a
// Kind byte, then the payload, at most MaxMessageSize bytes in all, with up
// to MaxFiles descriptors.
//
// The supervisor and a worker:
//
//	supervisor → worker  Init    (JSON Init) once, first, with the protocol version
//	supervisor → worker  Config  (JSON, or a sealed memfd for a large one) after Init and on change
//	worker → supervisor  Ready   (empty) once sandboxed: the worker serves from now on
//	supervisor → worker  Listeners (JSON []Listener) before each Gate, and whenever the shared listeners change
//	supervisor → worker  Gate    (the worker's ends of its two sockets to the gate) for each gate, one that runs after Ready included
//	supervisor → worker  Blob    (a sealed memfd attached) each of the space's blob seeds, once per worker, before the Config that names it
//	supervisor → worker  Program (JSON Program; a connection to it while it runs) after Ready and whenever a transport's program starts or ends
//	supervisor → worker  Report  (empty) when the node's status is read; one at a time
//	worker → supervisor  Report  (JSON, the agent's to read) after each Report
//	supervisor → worker  Problems (JSON, the agent's to read) after the first Programs and on change: what is wrong with the server, to the node owner's space's worker alone, if its map wants it told
//	worker → supervisor  Map     (a sealed memfd attached) a newer map a peer handed over, for the supervisor to check
//	worker → supervisor  P2P     (JSON P2P) an address learned from a peer that the worker wants to send to, or gives back
//	supervisor → worker  P2P     (JSON P2P) after each it wants: granted, or why not
//	supervisor → worker  Kept    (JSON, the worker's own) once, before the first Config: what it sent the last time
//	worker → supervisor  Kept    (JSON, the worker's own) whenever it changes
//	supervisor → worker  Stop    (empty) shut down and exit 0
//
// The supervisor and the gate, whose payloads are package gate's:
//
//	supervisor → gate  Init     (JSON) once, first, with the protocol version
//	supervisor → gate  Links    (a sealed memfd attached) then, and on change: every space's inbound links
//	supervisor → gate  Listen   (JSON; the bound socket) per public listener
//	supervisor → gate  Gate     (the space's id; the gate's ends of its two sockets to a worker) per worker process
//	supervisor → gate  Counters (empty) periodically; one at a time
//
// The gate and a worker, on the second of their sockets:
//
//	gate → worker  Stream   (listener id, consumed bytes, bytes read from the target; the connection's fd and the target's, if any) per routed connection
//	gate → worker  Counters (JSON SharedCounters) periodically: the space's own shared-listener figures
//
// The first carries only Datagrams messages, both ways: one or more
// datagrams that were read or written together, each behind a DatagramHeader
// (the shared listener's id and the remote address: where it came from, or
// where the reply goes) and its length, untouched.
//
// EOF on the control socket means the other side is gone. Kinds a side
// doesn't know are errors, not ignored: both ends are always the same
// binary, which the version in Init confirms. Between the gate and a worker
// they are ignored, as is whatever is malformed (Conn.Each): the gate may be
// taken over, and must not be able to end a worker.
//
//archcheck:ports-only a server's processes talk over it (DESIGN.md "Repository layout")
package ipc
