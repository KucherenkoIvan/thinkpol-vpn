---
id: TP-305
title: "Bound the outer stream's unsent buffer"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: M
depends_on: []
refs: [PRD#non-functional-requirements, docs/design/transports.md#transports]
owner: "agent-tp305"
branch: "tp-305-notsent-lowat"
---

## Goal
A reality link keeps only a small amount of data unsent in its outer TCP socket, so a packet queued behind a burst waits in the path layer's queue (where TP-302's lanes and CoDel can act) and not in the kernel. Set TCP_NOTSENT_LOWAT, or the platform's equivalent, on reality sockets.

## Context
Measured in TP-302 (lab, netem with 100 ms round trip):
- At 2–20 Mbit/s the outer TCP held 0.1–1.2 MB unsent under any link queue. That dominated delay under load and kept WireGuard handshakes about 7 s late.
- With the outer buffer capped at 64 KB, at 2 Mbit/s the median ping under load went from 748 to 148 ms and handshakes from 3.4 s late to 0.16 s.
- The cap in TP-302 was the namespace's send buffer, not TCP_NOTSENT_LOWAT, which capped goodput at about 1.4 Mbit/s there; the value has to be measured.

## Scope
- Set it on Linux, on both dialled and accepted reality sockets (the server's accepted ones are handed through the supervisor to a worker).
- Find what macOS offers (and, later, Windows) and write it down; set it where it exists.
- Measure throughput at long round trip and high rate, since too small a value caps throughput; pick the value from the numbers.

## Out of scope
- The writer's per-packet records: TP-304.
- Outer congestion control.

## Acceptance
- [ ] Linux sets it on reality sockets; the macOS and Windows options are written in Notes
- [ ] a lab test at 2 Mbit/s with default kernel buffers where handshakes complete on time and the median ping under load is well below TP-302's figures (720 ms median, about 7 s late)
- [ ] no throughput loss at 100 Mbit/s with 100 ms round trip, against master
- [ ] the chosen value justified by a numbers table in Notes
- [ ] every new test is mutation-checked, the mutations listed in the Log
- [ ] `make lint` and `make test` pass

## Notes
- TP-304 changes the same reality write path; the two can be built in either order.

## Log
- 2026-12-02 created in backlog (owner gave the go)
- 2026-12-02 backlog → in-progress — owner: agent-tp305, branch: tp-305-notsent-lowat
