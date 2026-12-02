---
id: TP-304
title: "Write queued frames to a stream transport in one record"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: M
depends_on: []
refs: [PRD#non-functional-requirements, docs/design/transports.md#transports, docs/design/overlay.md#data-plane-every-node-one-binary]
owner: ""
branch: ""
---

## Goal
A link on a stream transport writes every frame already waiting in its send queue in one write, so a busy link pays one TLS record and one TCP syscall per batch instead of per packet. Today a link's single writer (internal/dataplane/path, `writeLoop`) does one `tls.Write`, and so one record and one `write` syscall, per packet; on a relay that one goroutine saturates a core and caps the whole tunnel. Nothing waits to fill a record: an idle or lightly loaded link writes exactly as today.

## Context
Measured in the lab (2026-12-02, LAN-like, a relay in container mode between two devices, real WireGuard timers):
- The relay's writer toward the receiving device runs at about 100% of one core, 87% of it in the `write` syscall. More CPUs don't help: 2 → 6 CPUs left TCP at 156–197 Mbit/s.
- A branch hack that drained the queued packet frames into one write of up to 16 KB took TCP through the tunnel from about 185 to 613–682 Mbit/s, and UDP offered at 400 Mbit/s from 55–60% loss to 0.0–0.1%. `path.queue_full` fell from about 230k to about 400 per run.
- CPU per Mbit/s fell about 3.4×; the relay's writer dropped to about 63% of a core. Idle overlay ping was unchanged (0.9–1.5 ms). Memory: about 17 KB of write buffer per link.
- The next limits after it are WireGuard's crypto goroutines and the inner TCP, not the path layer.

## Scope
- **Design first:** update the rule in docs/design/transports.md (and the reality and transport package docs) that refuses batching. That rule exists because a batching window holds packets to fill a record: it adds delay and a timer rhythm a censor can see, and reality never honoured the map's batching window, so it refuses one rather than weaken it. What replaces it here is not a window: only frames already queued are coalesced, nothing waits to fill a record, and the map's batching window stays refused. Say how padding applies (per record, not per packet unit) and how the MinRecord floor and RR65 read afterwards.
- path: the writer drains frames already queued (after the lanes' order from TP-302: probes, the WireGuard control lane, packets) into one batch up to a byte cap (16 KB, one full record); each frame is stamped and counted as today.
- reality: a batch write that appends a unit per frame and does one `tls.Write`. The receiver's wire format is unchanged, so old and new ends interoperate.
- udp and other datagram transports keep one datagram per packet.

## Out of scope
- A batching window or any added delay: stays refused.
- A larger overlay MTU on stream-only paths (5× in the same research): a separate decision.
- The outer TCP's unsent buffer: TP-305.

## Acceptance
- [ ] the design docs updated: why the batching rule existed and what replaces it (no added delay, only already-queued frames), reviewed by the owner before code lands
- [ ] a lab throughput test asserts a floor at LAN speed through a relay
- [ ] no added latency at low load: a lab ping under light traffic stays the same as master's
- [ ] **gate:** the censor-lab matrix runs green with coalescing on
- [ ] **gate:** a record-size histogram under load is compared against browser bulk transfers, and the distribution is documented in Notes
- [ ] macOS measured if possible (else noted)
- [ ] every new test is mutation-checked, the mutations listed in the Log
- [ ] `make lint` and `make test` pass

## Notes
- **Shipping is blocked until both gates pass** (censor matrix, record-size histogram). Under load, records grow from one ~1.4 KB record per packet to up to 16 KB; a WireGuard handshake merged with data no longer gets a record of its own, which changes what the wireguard-rhythm censor sees.
- TP-305 changes the same reality write path; the two can be built in either order.
- Found by the TP-299 research; the research branch is never merged.

## Log
- 2026-12-02 created in backlog (owner gave the go)
