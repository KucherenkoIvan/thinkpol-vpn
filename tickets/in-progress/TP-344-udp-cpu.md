---
id: TP-344
title: "`udp` costs a relay far less CPU"
milestone: M3
area: dataplane/transport/udp
stream: transports
repo: thinkpol-vpn
size: L
depends_on: []
refs: [docs/design/transports.md#transports]
owner: agent-tp-344
branch: tp-344-udp-cpu
---

## Goal
A relay carries two to three times more `udp` traffic per core than today's 55–82 Mbit/s.

## Decisions
- Nothing yet.

## Won't handle
- Faster encryption or a different wire format: the gain is in how packets are read, handed over and written.

## Done when
The same relay, before and after, with the same load: CPU per packet and Mbit/s per core. Behaviour on a bad network is unchanged.

## Notes
- Measured: most of the cost is one system call per packet, the hop between the supervisor and the worker, and an allocation per packet in `serverLink.deliver`. The expected 150–200 Mbit/s per core is an estimate.

## Log
- 2026-12-22 created in backlog
- 2026-12-22 backlog → in-progress — owner: agent-tp-344, branch: tp-344-udp-cpu
