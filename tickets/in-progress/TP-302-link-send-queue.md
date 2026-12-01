---
id: TP-302
title: "Link send queue: protect WireGuard handshakes, bound time in queue"
milestone: M3
area: dataplane/path
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [PRD#non-functional-requirements, docs/design/overlay.md#data-plane-every-node-one-binary]
owner: "agent-tp302"
branch: "tp-302-send-queue"
---

## Goal
A saturated link keeps WireGuard's handshakes moving and keeps the time a packet waits in its send queue bounded. Today each link has one 256-packet tail-drop queue for every packet frame (internal/dataplane/path/link.go), with no byte or time limit: at 2–5 Mbit/s and 70–130 ms that is 10–14 times the path's bandwidth-delay product, so inner TCP sees up to about a second of extra delay before a burst of drops. WireGuard's handshake messages and keepalives go through Bind.Send into that same queue (path/bind.go), so they wait behind it and are tail-dropped with data; only the path's own probes have a lane of their own.

## Scope
- WireGuard handshake messages (types 1–3: initiation, response, cookie reply) go into a small priority lane with a cap and a drop counter of its own, served after probes and before data. A flood of initiations must not starve probes. Decide whether keepalives (empty data messages) can be told apart cheaply, and whether they join the lane.
- Drop packets that have waited longer than a bound, at dequeue: a fixed cap (100–200 ms) or CoDel (target 5 ms, interval 100 ms), picked by measurement, and counted apart from tail drops. `path.queue_full` keeps its meaning, or is renamed cleanly with the status and API docs.
- Lab measurement, short runs: netem at 2, 5, 20 and 100 Mbit/s with 100 ms round trip, one reality link, a saturating iperf3 TCP plus a ping, and rekeys. Master against the change for goodput, ping round trip under load, inner retransmits, handshake drops and time to complete a handshake; also a smaller QueueLen (32 or 64) alone, as the cheap baseline.

## Out of scope
- The write path (record sizes, batching), the outer congestion control and TCP_NOTSENT_LOWAT: separate experiments, on hold.
- The udp transport's MTU: TP-300.
- The reality link's throughput ceiling: TP-299.

## Acceptance
- [ ] handshake messages bypass the data queue through a capped lane with its own drop counter; probes still go first (unit test)
- [ ] the keepalive decision is written in Notes, with the reason
- [ ] packets that waited past the bound are dropped at dequeue and counted apart from tail drops (unit test); the status and API docs name the counters
- [ ] the numbers table (master, smaller QueueLen alone, the change) is in Notes, and the chosen time bound is justified by it
- [ ] a lab test asserts that handshakes complete under saturation and that the round trip under load stays under a stated bound
- [ ] every new test is mutation-checked, the mutations listed in the Log
- [ ] `make lint` and `make test` pass

## Notes
- Field evidence: about 49k `path.queue_full` drops on one congested link.

## Log
- 2026-12-01 created in backlog
- 2026-12-01 backlog → in-progress — owner: agent-tp302, branch: tp-302-send-queue
