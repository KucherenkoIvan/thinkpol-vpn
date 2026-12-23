---
id: TP-354
title: "A busy udp socket doesn't drop packets"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: S
depends_on: []
refs: [docs/design/transports.md#transports]
owner: agent-tp-354
branch: tp-354-udp-receive-buffer
---

## Goal
A download through a relay over `udp` goes as fast as the relay can forward. Today it slows down because the relay's kernel throws packets away while the relay still has processor time left.

## Decisions
- **What was measured** on a real space with a slow relay: one TCP copy between two devices ran at 120 to 150 Mbit/s. The relay's public socket dropped 191 of 149,000 packets (`RcvbufErrors`), and no counter of ours on any node moved. The relay used 1.65 of its 2 cores, and carried 278 Mbit/s in another direction at the same cost.
- **The cause:** we never ask for a receive buffer. Linux gives 208 KiB, which is a few milliseconds of traffic at this rate.
- Ask for a bigger one on every `udp` socket, on servers and devices, on every OS. No setting for it.
- Without the right to go past the system's limit, take what the system gives. Never fail for it, never change a system setting.

## Done when
In the lab, a TCP transfer through a relay over `udp` that dropped packets in the relay's socket before drops none or next to none, and is faster. Both numbers are in the log below.

## Log
- 2026-12-23 created in progress, from a measurement on a real space — owner: agent-tp-354, branch: tp-354-udp-receive-buffer
