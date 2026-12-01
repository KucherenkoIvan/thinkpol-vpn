---
id: TP-299
title: "Links top out near 5 Mbit/s at ~100 ms round trip"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: M
depends_on: []
refs: [PRD#non-functional-requirements, docs/design/overlay.md#data-plane-every-node-one-binary]
owner: ""
branch: ""
---

## Goal
Find what caps a reality link's throughput at about 5 Mbit/s once the round trip is around 100 ms, and propose a fix. This pass is diagnosis only: a lab test that reproduces the ceiling, throwaway instrumentation on the branch, the limiter named with file and line, and a proposed fix with its risks. No fix is merged here.

## Scope
- Reproduce in the lab: a relay in container mode with the runbook's run line and two devices, with netem delay on the links' underlay (0, 25, 50, 100 ms round trip, and 0.5% loss at 50 ms). Measure UDP at 5, 20 and 50 Mbit/s and TCP with 1 and 4 streams between the devices' overlay addresses, and device to relay where the relay can be reached. If the ceiling scales as about K/RTT, find K.
- Find the limiter: the reality transport, the link framing, the relay's forwarding between links, the data plane's queues, and the outer TCP (socket buffers, TCP_NOTSENT_LOWAT, Nagle, the write path's batching and flushes). Test each candidate by changing it on the branch and measuring again.
- Read how darwin re-applies the route table (a device's status showed `route table: 2 routes, re-applied 42 times` after 28 minutes beside another VPN that has an exit node): what triggers a re-apply, whether a no-op re-apply changes anything, and whether that count suggests a loop.

## Out of scope
- Merging a fix: a follow-up ticket, once the owner has the diagnosis.
- The lab's general link-impairment API and the added-delay gate: TP-162.

## Acceptance
- [ ] a lab test reproduces the ceiling (or shows it doesn't reproduce), with the numbers table in Notes
- [ ] the limiter named with file:line and the mechanism, with before and after numbers from a change on the branch
- [ ] a proposed fix with its risks (disguise and traffic shape, memory per link, fairness between links) and the lab test that would guard it
- [ ] the darwin re-apply question answered from the code

## Context
Measured on 2026-12-01 on a real mesh: a relay on a remote VPS, two devices on a home network, one through another VPN's exit. Device A → relay → device B, iperf3 between the devices' overlay addresses.

- Path: each device holds a reality link to the relay. Link round trip 79–95 ms (device A) and about 75 ms (device B); the overlay ping between the devices is about 125 ms.
- TCP: 4.0 Mbit/s A→B with 841 retransmits in 10 s; 2.3 Mbit/s B→A. Four parallel ssh streams together got 3.1 Mbit/s, the same as one.
- UDP: offered at 5 Mbit/s, 4.8 Mbit/s arrives with 0% loss both ways. Offered at 20 Mbit/s, 4.1–4.6 Mbit/s arrives with 75–77% loss. A hard ceiling of about 4.5–5 Mbit/s, symmetric.
- The same legs without thinkpol (plain ssh): device B ↔ relay host 47.7 up / 18.5 down; device A ↔ relay host 14.4 / 29.3. The legs are 3–10× faster than the overlay.
- The relay container: 5–9% CPU during the transfer (capped at 0.5 CPU), 13 MiB, the host's load about 0.
- An earlier lab dry run (sub-millisecond round trip) reached about 85 Mbit/s through the same relay run line.
- Hypothesis (unverified): a fixed amount in flight per link or per relay forward, about 64 KiB (64 KiB / 95 ms ≈ 5.5 Mbit/s).

## Notes
- Follow-ups: TP-300 (the udp transport's overlay MTU blackholes full-size packets), TP-301 (route-table re-applies on devices), TP-303 (redial a link whose outer connection keeps losing packets), TP-304 (write queued frames to a stream transport in one record), TP-305 (bound the outer stream's unsent buffer).

## Log
- 2026-12-01 created in backlog (owner: "debug the connection issue")
