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
- [x] the overlay MTU matches what the real path carries (by discovery or a safe default plus a per-link setting, as the design decides)
- [x] no silent blackhole: an oversize packet is reported or fragmented, and a test shows it
- [x] a reality-only path keeps its MTU when udp is only a fallback endpoint, or Notes explain why that isn't feasible
- [x] a lab test with a 1450-byte underlay MTU fails on master before the fix and passes after it
- [x] a link on a fallback endpoint returns to the preferred endpoint once it is reachable again, make-before-break, and a lab test shows it within a stated time and traffic-gap bound
- [x] the overlay MTU follows the links that are up, and the design says how a change while connected is applied without flapping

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

## Review findings
Round 1 reviews (correctness, cross-family, design, style) at 966930b1; one blocker, all accepted.

- [ ] B1 Make before break never loses the working link: if the successor closes during the retire window, the retire is cancelled, the fallback becomes active again and is held; if the fallback dies while a preferred candidate is up in its test window, the candidate is promoted instead of closed. Tests for both windows.
- [ ] S1 Only links that carry traffic count for the overlay MTU (the active link, or one past its proof); a candidate under test never lowers it. Test: a udp-first map with udp dying every round leaves the MTU alone.
- [ ] S2 Real make before break when the dialer follows: the handover is pinned so data moves to the new link before the old one closes; a test asserts that data, not just the gap, moved before the retire, and names the assertion that catches break before make.
- [ ] S3 Background dials wait a random jitter each time; a RESIDUAL-RISKS row for a device that keeps retrying a preferred endpoint a censor blocked; path-liveness.md mentions it.
- [ ] S4 An endpoint whose promoted link died soon after the move is penalized (backoff), so a censor that passes probes but kills bulk can't make the link oscillate.
- [ ] S5 link_mtu is defined in the terms the operator means and documented; values that leave the overlay below MinOverlayMTU are rejected at spec and config time; reference.yaml's example fixed; node.json link_mtu caps only this node while the spec value binds both ends; configuration.md's default corrected; RR70 wording.
- [ ] S6 Acceptance "no silent blackhole" reworded: a packet the transport refuses is reported; drops on the path stay silent until path MTU discovery (RR70).
- [ ] S7 Only the link follower raises the MTU (with its hold); a map Apply takes min(new, current) and nudges the follower.
- [ ] S8 An MTU re-apply is not a map apply: its own trace step, LastApply and the last error untouched; the last section is recorded only once it applied; a failed re-apply is retried with backoff.
- [ ] S9 The "overlay MTU space-wide" note stays in internal/dataplane/doc.go, and an RR row says what mixed per-device MTUs lose (relayed non-TCP packets above the smaller MTU; chains with udp between servers).
- [ ] S10 Lab time: the stall gets a short timeout and the raise hold is settable for the lab; the new tests don't push the default stream further over budget.
- [ ] S11 Structure: a pure LinkBudgets method for the up links' MTU; budgetAndDropTooSmall; AcceptedInbound returns (InboundConfig, LinkBudgets) and the engine calls it; OverlayMTU test-only; a link's map MTU stored once in dataplane (PathConfig.LinkMTU); neighbor.promote; the prefer code in path/prefer.go; the re-apply error logged as a warning; applyTraced → applyLocked.
- [ ] N1 preferred() indexes; plain selects in tryPreferred; hold's explicit result; a min expression in devmap/plan.go.
- [ ] N2 Stale test comment, sleeps → eventually, unused parameter.
- [ ] N3 A constraining link_mtu reaches an old reader only as an ignored field: noted.
- [ ] N4 An endpoint move resets UpFor (Failover's hold-down restarts): noted or fixed; the test comment that claimed checks it didn't do fixed.

## Log
- 2026-12-01 created in backlog
- 2026-12-01 backlog → in-progress — owner: agent-transport, branch: tp-300-udp-mtu
- 2026-12-01 cause confirmed in code and in the lab: on master's budget (udp default forced back to 1500, the lab test told to expect 1320) TestTCPCrossesAUDPLinkOnAnMTU1450Underlay fails: the 1320-byte DF ping is lost and a 1 MB TCP upload delivers 0 bytes; the test also runs that budget as its control half (-link-mtu 1500 on both ends)
- 2026-12-01 fixes: udp default link MTU 1460 (overlay 1280), link_mtu per link in the map and the spec, overlay MTU from the links that are up (lower at once, raise after 10 s, re-apply), oversize warning per link, return to the preferred endpoint make before break; design in docs/design/transports.md "MTU" and overlay.md, RR70 for what path MTU discovery would still find
- 2026-12-01 new tests: path TestALinkReturnsToItsPreferredEndpoint, TestALinkDoesNotRaceAnEndpointOfItsOwnTransport, TestAPreferredEndpointMustStayUpBeforeTrafficMoves, TestOversizePacketsAreCounted (warning); dataplane TestTheOverlayMTUFollowsTheLinksUp, TestOverlayMTUStartsFromTheFirstEndpoints, TestOverlayMTU (map and node link MTU cases); devmap TestLinksTakeTheSmallerLinkMTUOfTheirEnds, spec errors for link_mtu; netmap round trip carries link_mtu; lab TestTCPCrossesAUDPLinkOnAnMTU1450Underlay, TestALinkReturnsToRealityAfterFallingBackToUDP
- 2026-12-01 mutations, each caught by its test (unit, on the Mac): preferable always false; preferable and prefer ignore the transport; no proof before the move; the fallback never retired; break before make (fallback closed before the move); start from every endpoint; the map's link MTU ignored; the node's setting not capping the map's; udp default back to 1500; raise without the hold; never lower while connected; the follower never woken; the writer drops link_mtu; the reader drops an inbound link's link_mtu; a link takes the larger link_mtu; the spec takes any link_mtu; a refused long packet not logged; an inbound link's map MTU ignored. Lab (on the Mac): no return to the preferred endpoint fails TestALinkReturnsToRealityAfterFallingBackToUDP (no active reality link within 40 s); udp default 1500 fails TestTCPCrossesAUDPLinkOnAnMTU1450Underlay (MTU 1320, and with the expectation moved, the crossing assertions)
- 2026-12-01 lab runs at ee828e6c: TestALinkReturnsToRealityAfterFallingBackToUDP back on reality 4.8 s and 5.8 s after the unblock (bound 30 s), longest gap between 200 ms pings across the move 209 ms and 210 ms (bound 1 s), MTU back to 1370 9.8–10.0 s after the udp link closed (bound 20 s); TestTCPCrossesAUDPLinkOnAnMTU1450Underlay, TestM0, TestTheNodeFileSetsUp (now 1280 by default), TestLinksUnderTraffic, TestUpRunsTheM0Space pass; lab-gotest ./internal/dataplane/... passes (engine on real TUNs at 1280)
- 2026-12-01 checks: Mac make lint 0, GOOS=linux go vet ./... 0, go test of the touched packages 0; make test 0; full make lab-test: every test passed, exit 2 only for the default stream's wall time (19m34s over its 15 m budget, another ticket's lab sharing the machine), reality / active prober not judged
- 2026-12-01 out of scope: path TestAReattachedFarEndIsAckedAfresh flakes on master too (6 of 200 runs); TP-302 changes the same link write loop
- 2026-12-01 deferred: path MTU discovery (full-size probes, or DF on udp sockets with the kernel's learned path MTU lowering a link's budget), RR70
- 2026-12-01 in-progress → review
- 2026-12-02 review → in-progress, owner: agent-transport (fix round 1: Review findings B1, S1–S11, N1–N4)
