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

## Won't handle
- A refused size isn't tried again smaller: the system's default stays. macOS allows 8 MiB by default, and its own default is already 768 KiB.
- Only a server's public `udp` listeners show the kernel's drops, on Linux only. Drops at the socket of a dialed link, or of a device's own listener, show in no counter of ours.
- The kernel counts a run of datagrams it had joined as one drop, so status may show fewer than were lost. Zero still means none.
- A server whose owner raised `net.core.rmem_default` above 2 MiB gets 2 MiB on these sockets: more would only add delay.
- With `supervisor` isolation, a space's worker may not go past `net.core.rmem_max` on the links it dials itself, such as an entry's to its exit: its rights hold only in its own user namespace. It gets twice that limit, so the full 2 MiB where the limit is 1 MiB or more, and 416 KiB, twice the size before, where it is 208 KiB. More would need the supervisor to set it on the worker's socket. The public listener is the supervisor's own and isn't affected, nor is `container` isolation.

## Done when
In the lab, a TCP transfer through a relay over `udp` that dropped packets in the relay's socket before drops none or next to none, and is faster. Both numbers are in the log below.

## Log
- 2026-12-23 created in progress, from a measurement on a real space — owner: agent-tp-354, branch: tp-354-udp-receive-buffer
- 2026-12-23 `transport.NewBatchConn`, which every `udp` socket goes through, asks for 1 MiB (Linux keeps 2). `thinkpol status` shows a public listener's own drops ("dropped by the kernel"). Measured in the lab: one TCP copy between two devices through a relay held to 2 CPUs, 20 ms round trip, links of 400 Mbit/s, order before, after, after, before, three copies of 10 s each. Before: 73 to 112 Mbit/s (median 94), 7 to 661 drops at the relay's socket in every copy (968 against 771,000 reads in all, both counting a joined run as one). After: 119 to 160 Mbit/s (median 134), no drops against 1,061,000 reads. The machine was shared, so the speeds vary; no copy after was slower than any before. `SndbufErrors` stayed 0 in both, so the send buffer is left alone. The measurement's test is in this branch's history, not kept.
- 2026-12-23 in-progress → review — reviewed by go-paranoid and Grok. Fixed: what the drop counter counts, the package doc. Added to "Won't handle": a joined run is one drop, a raised `rmem_default`, a worker's dialed links. Left: `TestTheSocketCountsWhatTheKernelDrops` could fail if the kernel put off loopback delivery, not seen. Not verified: a real relay, macOS and Windows under load.
- 2026-12-23 review → done — merged. The same copy between two real machines is repeated after the next mesh update
