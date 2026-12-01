---
id: TP-300
title: "Overlay MTU from the links that are up, no udp blackhole, and a return to the preferred endpoint"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: L
depends_on: []
refs: [docs/design/transports.md#transports, docs/design/overlay.md#data-plane-every-node-one-binary]
owner: agent-transport
branch: tp-300-udp-mtu
---

## Goal
Overlay packets of the advertised MTU reach the other end on every transport, so TCP over a udp link works at its default MSS. Today the udp transport advertises an overlay MTU its real path can't carry, and oversize packets vanish without a trace.

## Scope
- Decide in design how the overlay MTU is set: path MTU discovery, or a safe default plus a per-link setting. Write the decision into the transports design.
- Make oversize packets visible: either report them (ICMP too-big to the sender, a counter, a log line) or fragment them; no silent drop.
- Stop a udp endpoint from lowering the MTU of links that don't use it, where feasible: a reality-only path keeps its MTU when udp is only a fallback.
- A lab test with an underlay MTU of 1450.
- Return to the preferred endpoint (added 2026-12-01, owner): while a link runs on a fallback endpoint, dial the higher-priority endpoint in the background with backoff and move to it make-before-break once it proves itself.
- Take the overlay MTU from the links that are up, not from every listed endpoint, and decide how an MTU change while connected is applied without flapping.

## Out of scope
- The reality link's throughput ceiling: TP-299.

## Acceptance
- [ ] the overlay MTU matches what the real path carries (by discovery or a safe default plus a per-link setting, as the design decides)
- [ ] no silent blackhole: an oversize packet is reported or fragmented, and a test shows it
- [ ] a reality-only path keeps its MTU when udp is only a fallback endpoint, or Notes explain why that isn't feasible
- [ ] a lab test with a 1450-byte underlay MTU fails on master before the fix and passes after it
- [ ] a link on a fallback endpoint returns to the preferred endpoint once it is reachable again, make-before-break, and a lab test shows it within a stated time and traffic-gap bound
- [ ] the overlay MTU follows the links that are up, and the design says how a change while connected is applied without flapping

## Context
Measured on 2026-12-01: a Linux device on a home network, linked to a relay on a remote VPS.

- On the udp transport the overlay MTU is 1320, but only packets up to 1288 bytes pass (ping with DF set), while the underlay path carries about 1448.
- TCP with the default MSS stalls at 0 upload; with `-M 1000` it gets 2.3 Mbit/s.
- Whenever udp is among a link's endpoints, every node's overlay MTU drops to 1320, even on reality links (1370 otherwise).

## Notes
- Follow-up from TP-299's measurements.

## Log
- 2026-12-01 created in backlog
- 2026-12-01 backlog → in-progress — owner: agent-transport, branch: tp-300-udp-mtu
