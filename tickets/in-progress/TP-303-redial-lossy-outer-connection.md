---
id: TP-303
title: "Redial a link whose outer connection keeps losing packets"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: M
depends_on: [TP-300]
refs: [docs/design/path-liveness.md#busy-links, docs/design/transports.md#transports, docs/design/overlay.md#data-plane-every-node-one-binary]
owner: "agent-transport"
branch: "tp-303-redial-lossy"
---

## Goal
A `reality` link whose outer TCP connection keeps losing packets moves to a fresh, cleaner connection on its own, make-before-break, without churning and without a pattern a censor could pick out. Today such a link stays slow for as long as the connection lives, because path liveness only sees silence, not loss.

## Scope
- Read the outer socket's TCP_INFO on `reality` links: on Linux (`tcpi_bytes_retrans`, `tcpi_bytes_sent`, `tcpi_total_retrans`, `tcpi_snd_cwnd`, RTOs), and on macOS its equivalent where one exists (`TCP_CONNECTION_INFO`); where none exists, say so and skip.
- A link turns lossy when its resent share passes a threshold, about 2% of bytes sent, measured over a window under traffic (an idle link is never judged).
- A lossy link dials a second connection to the same far end, compares the two under the link's traffic for a short window, and moves to the better one make-before-break; the worse one closes.
- Back off between tries (growing per failed try) and cap how often a link redials (per hour), so a uniformly lossy path doesn't churn and the client never redials in a rhythm a censor could notice.
- Write the design into the transports or path-liveness design: how loss-driven redial relates to path liveness (silence closes and redials; loss only replaces) and to any return-to-preferred rule failover gets, so the two never fight.

## Out of scope
- Coalescing queued frames into one write (the outer MSS splits each record into two segments): its own ticket.
- The throughput ceiling: TP-299.
- `udp` links: no outer TCP connection to read.

## Acceptance
- [ ] a lab test where one outer connection gets per-flow loss (netem/tc on that 5-tuple only), and the link moves to a clean connection within a time stated in the design
- [ ] no flapping under uniform loss: with the same loss on every flow, the link redials at most the cap's number of times and then stays
- [ ] counters for redials (tried, moved, kept) and one log line per redial with the two connections' resent shares
- [ ] the design written, with the threshold, window, backoff and cap and their reasons

## Context
Measured on 2026-12-01 on a real mesh, a device on a home network and a relay on a remote VPS. On one network path to the relay, some outer connections lost 5–10% of their packets for their whole life (cwnd 9–17, 12–15 RTOs, 5–6% of bytes resent, about 1 Mbit/s), while a fresh connection minutes later was clean (cwnd 48 → 200, 4 KB resent in 9 MB, 16–34 Mbit/s). Plain TCP and ICMP to the same host showed the same per-connection fate, so the loss belongs to the path, per 5-tuple, not to thinkpol. One bad connection stayed bad for 1 h 22 min.

## Notes
- Depends on make-before-break link replacement: TP-300 built it for a link's return to its preferred endpoint (internal/dataplane/path/prefer.go).
- Built after a sweep confirms the pattern (per-5-tuple loss that a fresh connection escapes).

## Log
- 2026-12-01 created in backlog (owner: measurement follow-up)
- 2026-12-02 depends_on: [TP-300], whose return to the preferred endpoint brought make-before-break link replacement; Notes updated
- 2026-12-02 backlog → in-progress — owner: agent-transport, branch: tp-303-redial-lossy
