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
- Cause, confirmed in code (2026-12-01): every link was budgeted on a 1500-byte network (`DefaultLinkMTU`, internal/dataplane/overlay.go), so unshaped udp got 1500 − 48 − 74 − 26 − 32 = 1320, a 1480-byte datagram over IPv4. The udp transport sets no DF of its own and learns nothing of the path: it reacts only to EMSGSIZE, which comes only when the kernel already knows a smaller MTU. On a path that carries 1448 the budget would be 1288, the measured limit. And `OverlayMTU` took the minimum over every listed endpoint, a fallback included, so a reality-only node ran at udp's 1320.
- Decision (docs/design/transports.md "MTU"): a safe default plus a per-link setting, no path MTU discovery yet. udp assumes a network MTU of 1460 (`udp.DefaultLinkMTU`, through the new `transport.LinkMTUDefaulter`), budgeted as IPv6 as before: an unshaped udp overlay of 1280, IPv6's minimum, which fits IPv4 paths of 1440 bytes and more. Stream transports keep 1500 (reality 1370). The map carries a link's network MTU (`link_mtu` on Endpoint and InboundLink, netmap.proto fields 6 and 7); the spec sets it per node and a link takes the smaller of its two ends'. The node's own `link_mtu` caps the map's, and replaces the default where the map says nothing.
- The overlay MTU follows the links that are up (internal/dataplane/mtu.go): it starts at the smallest budget of the links' first endpoints and the links accepted; a smaller budget applies as soon as its link is up (what is sent past it is lost); a larger one only after a 10 s hold (`EngineConfig.MTURaiseHold`), so a flapping link moves it at most once per hold; with no link up it stays. A change re-applies the last section at the new MTU, sessions kept, which turns the overlay's IPv6 off below 1280 and back on above it (unit test with a 1300-byte link MTU).
- Oversize: what a transport refuses as too long is counted (`path.too_large`, as before) and now logged as a warning, once per link. A packet the path itself drops is still silent: that needs path MTU probing, left out (RESIDUAL-RISKS.md RR70). Follow-up candidates: probes at a link's full size, and DF on udp sockets with the kernel's learned path MTU (IP_MTU) lowering the link's budget.
- Return to the preferred endpoint (internal/dataplane/path/link.go `hold`, `prefer`): while a dialed link is up on a fallback endpoint, earlier endpoints of other transports are dialed in the background, a round every 2 s doubling to 60 s (`Options.PreferRetry`); the first whose link stays up 3 s (`Options.PreferProof`) becomes the neighbor's active link, and the fallback closes 1 s later with a close notice (make before break). Endpoints of the link's own transport are not raced: a listener keeps one link per credential (udp follows the newest sender, reality supersedes), so the two links would fight over one far end.
- The failover hold-down (path.Failover, 20 s) is between hops, not endpoints, and is unchanged.

## Log
- 2026-12-01 created in backlog
- 2026-12-01 backlog → in-progress — owner: agent-transport, branch: tp-300-udp-mtu
