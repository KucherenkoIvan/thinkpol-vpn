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
owner: agent-tp299
branch: tp-299-link-throughput
---

## Goal
Find what caps a reality link's throughput at about 5 Mbit/s once the round trip is around 100 ms, and propose a fix. This pass is diagnosis only: a lab test that reproduces the ceiling, throwaway instrumentation on the branch, the limiter named with file and line, and a proposed fix with its risks. No fix is merged here.

## Scope
- Reproduce in the lab: a relay in container mode with the runbook's run line and two devices, with netem delay on the links' underlay (0, 25, 50, 100 ms round trip, and 0.5% loss at 50 ms). Measure UDP at 5, 20 and 50 Mbit/s and TCP with 1 and 4 streams between the devices' overlay addresses, and device to relay where the relay can be reached. If the ceiling scales as about K/RTT, find K.
- Find the limiter: the reality transport, the link framing, the relay's forwarding between links, the data plane's queues, and the outer TCP (socket buffers, TCP_NOTSENT_LOWAT, Nagle, the write path's batching and flushes). Test each candidate by changing it on the branch and measuring again.

## Out of scope
- Merging a fix: a follow-up ticket, once the owner has the diagnosis.
- The lab's general link-impairment API and the added-delay gate: TP-162.
- How darwin re-applies the route table (`re-applied 42 times` in 28 minutes beside another VPN with an exit node): TP-301 (filed for it, with the owner's yes, 2026-12-01).

## Acceptance
- [x] a lab test reproduces the ceiling (or shows it doesn't reproduce), with the numbers table in Notes: it doesn't reproduce at 100 ms (lab/throughput_test.go, opt-in)
- [x] the limiter named with file:line and mechanism; before and after numbers from the changes that address it (TP-303's lab, TP-304's profile on its own branch): the field cap is path loss, not code (inferred, Notes "Answered"); its remedy and before/after numbers are TP-303's lab. The LAN ceiling is the per-packet writer, internal/dataplane/path/link.go:630 (`writeLoop`, one `writePacket` per frame) into internal/dataplane/transport/reality/link.go:120 (one `tls.Write` per packet); its profile and before/after numbers are TP-304's.
- [x] a proposed fix with its risks (disguise and traffic shape, memory per link, fairness between links) and the lab test that would guard it: TP-303 (built and merged) and TP-304 (backlog, with its disguise gates, memory per link and lab floor)

## Context
Measured on 2026-12-01 on a real mesh: a relay on a remote host, two devices on a home network, one through another VPN's exit. Device A → relay → device B, iperf3 between the devices' overlay addresses.

- Path: each device holds a reality link to the relay. Link round trip 79–95 ms (device A) and about 75 ms (device B); the overlay ping between the devices is about 125 ms.
- TCP: 4.0 Mbit/s A→B with 841 retransmits in 10 s; 2.3 Mbit/s B→A. Four parallel ssh streams together got 3.1 Mbit/s, the same as one.
- UDP: offered at 5 Mbit/s, 4.8 Mbit/s arrives with 0% loss both ways. Offered at 20 Mbit/s, 4.1–4.6 Mbit/s arrives with 75–77% loss.
- The same legs without thinkpol (plain ssh): device B ↔ relay host 47.7 up / 18.5 down; device A ↔ relay host 14.4 / 29.3.
- Hypothesis then: a fixed amount in flight per link or per relay forward, about 64 KiB (64 KiB / 95 ms ≈ 5.5 Mbit/s).

## Notes

### Answered
- **No fixed ceiling in thinkpol at 100 ms (measured).** The lab carries 42–66 Mbit/s of single-stream TCP device to device through the relay at a 100 ms link round trip (200 ms overlay), and 64–99 Mbit/s device to relay. On 2026-12-02 the field had no 5 Mbit/s ceiling either: device ↔ relay over reality straight through the home network 70 up / 114 down, UDP at 20 Mbit/s with 0% loss both ways; inside another VPN's tunnel 31–72 up / 38–49 down; the day before, the same direct test gave 8.6 up / 98.6 down.
- **What capped the field (inferred from measurements, not from code).** The path to the relay's host, not the link:
  - a sweep of new TCP connections to that host, whatever the protocol (2026-12-01): about 6% got an unanswered SYN, about 20% lost 5–10% of their packets for their whole life, and fate did not follow the source port. A link that lands on such a connection runs at about 1 Mbit/s for as long as it lives (TP-303's context: cwnd 9–17, 5–6% of bytes resent; a fresh one 16–34 Mbit/s). TP-303 acts on it: a link resending 4% or more moves to a fresh connection; in its lab, 6% per-connection loss moved in 13–27 s, and the 2 s per-attempt connect gets past an unanswered SYN.
  - time-varying slowdowns of the disguised flow: in one session (2026-12-01) reality was slow until a moment, then fast, whatever the link's age (up 0.8–1 → 16.5–22 Mbit/s, down 2.9–5.6 → 22–33.5), while plain ssh to the same host in the same minutes ran 35–131 Mbit/s. Measured only; the cause (shaping of the flow by the network) is inferred. The upload table below is the same pattern.
  - one Linux device ↔ relay (2026-12-02): 2.8, 28.5, 17.7 and 13.2 up; 38 and 93 down, ping 75–363 ms. Very variable; consistent with the path, not a cap.
- **The LAN ceiling (measured).** A relay with no remote leg carried TCP 285/291 Mbit/s over the overlay. Profiling put the relay's ceiling at its per-link writer: one TLS record and one `write` syscall per packet (path/link.go:630 → reality/link.go:120). A branch hack coalescing queued frames took it to 613–682 Mbit/s (measured on TP-304's branch): TP-304.

### Refuted
- **64 KiB in flight per link or forward (measured):** it would cap a 100 ms link at about 5.5 Mbit/s; the lab carries ten times that at 100 ms, and the field did too on 2026-12-02.
- **The Linux TUN's offloads (measured):** no difference in the lab (interleaved on/off, table below; today on, off, on: 42.6 / 56.2 / 66.0 A→B) nor in a clean field A/B on the Linux device (7 alternating runs). The field toggle that suggested them was one before/after pair. No mechanism in the read or write path either: wireguard-go splits a TSO frame into the router's batch of 128 (router.go), well above the 66 segments of a 64 KiB frame at MSS 1000, and `router.read_errors` stayed zero.

### HyStart after an RTT jump (lab)
A delay switched on under live links ends cubic's slow start early on the outer TCP (HyStart): ssthresh stays tiny and the link grows for tens of seconds.
- 2026-12-01 (heads 38c5faa6 to 87a88884): `cwnd:100 ssthresh:16 rtt:100.4` on the reality link, about 40 s of 2–7 Mbit/s TCP and 30–40% UDP loss at 20 Mbit/s.
- 2026-12-02, merged master (head 87b1e82c), one cell with `THINKPOL_LAB_THROUGHPUT_LATE=1`: TCP A→B 4.25 Mbit/s, B→A 20.3, device to relay 42.3 / 49.4; ssthresh 18–33 on the outer TCP mid-transfer. UDP at 20 Mbit/s no longer loses (0% / 3.2%), so the send-queue and unsent-bound work (TP-302, TP-305) took the UDP symptom away, not the TCP one.
- Recommendation: not worth a ticket now. It costs tens of seconds once per RTT jump on a link, nothing in steady state, and TP-303 doesn't fire on it (no loss). The remedy (reset the congestion state, or redial on a sustained RTT jump) would add a redial rhythm for a transient. Worth revisiting if field logs show RTT jumps followed by minutes of slow links.

### Lab results
`THINKPOL_LAB_THROUGHPUT=1 THINKPOL_LAB_THROUGHPUT_ROWS=100ms THINKPOL_LAB_THROUGHPUT_MODES=on,off,on make lab-gotest PKG=./lab RUN=TestLinkThroughputUnderDelay`. Netem 50 ms each way on the router (link round trip 100 ms), TCP 1 stream for 10 s, UDP offered at 20 Mbit/s. Mbit/s; "on" is the TUN as wireguard-go creates it, "off" is `ethtool -K` of tso, gso, gro and sg on both devices.

| Run (head) | When the delay went on | Cell | TCP a→b | TCP b→a | UDP a→b / b→a loss | TCP a→relay / relay→a |
|---|---|---|---|---|---|---|
| 38c5faa6 | under live links | on | 7.1 | 7.7 | 40% | 38.7 / 29.1 |
| | | off | 20.9 | 19.4 | 0% | 73.9 / 53.6 |
| 41fd37c7 | under live links | off | 5.4 | 20.4 | 40.7% | 32.2 / 65.8 |
| | | on | 19.3 | 20.9 | 0% | 61.7 / 82.5 |
| | | off | 26.0 | 23.9 | 0% | 98.8 / 79.5 |
| | | on | 51.6 | 45.9 | 0% | 60.5 / 106.5 |
| 87a88884 | before the links came up | on | 50.5 | 49.7 | 0% | 105.0 / 73.8 |
| | | off | 39.6 | 50.1 | 0% | 91.6 / 88.1 |
| | | on | 54.4 | 49.2 | 0% | 62.9 / 72.4 |
| | | off | 52.0 | 49.6 | 0% | 60.7 / 100.5 |
| 87b1e82c (master merged, 2026-12-02) | before the links came up | on | 42.6 | 51.0 | 0% / 3.2% | 67.8 / 65.8 |
| | | off | 56.2 | 48.5 | 0% / 3.2% | 72.4 / 84.8 |
| | | on | 66.0 | 48.8 | 0% / 3.2% | 63.6 / 98.9 |
| 87b1e82c | under live links (`_LATE`) | on | 4.25 | 20.3 | 0% / 3.2% | 42.3 / 49.4 |

- No 2–7 Mbit/s cell with the delay set before the links come up, then or now. The outer TCP mid-transfer today: ssthresh 4115–4641 delay-first, 18–33 late.
- The 3.2% b→a UDP loss on today's runs is steady across cells; not investigated.
- Device-a's thinkpol CPU per Mbit/s was equal on and off (1.05–1.27 % of a core per Mbit/s, 2026-12-01).
- Not tested: a 6.x kernel.

### What stays in the lab
- `TestLinkThroughputUnderDelay` (lab/throughput_test.go): skips unless `THINKPOL_LAB_THROUGHPUT=1`, so a default lab run doesn't run it; asserts nothing, logs a table. Knobs: rows (rtt/loss/jitter), offload modes, `_LATE`, `_HOLD`. Its outer-TCP sample (`ss -tinm` on both ends) is what showed HyStart.
- `lab/labperf`: a small iperf (TCP with the sender's retransmits from TCP_INFO, paced UDP) and `offload` to read or set a TUN's offloads.
- Cut: the window-scaling stripper (the 64 KiB hypothesis is refuted).

### Upload through reality slowed on some networks
Measurements only, from a macOS device to the relay's overlay address (iperf3), 2026-12-01:

| Transport | Path | TCP up / down (Mbit/s) | UDP at 20 Mbit/s, up / down |
|---|---|---|---|
| reality | inside another VPN's tunnel | 98 / 42 | up 3% loss; down 0% |
| reality | straight through the home network | 8.6 / 98.6 | up 14.1 (26% loss); down 20 (0%) |
| udp | inside another VPN's tunnel | 22 / 15 | up 19.7 (0%); down 2.7 (56%) |
| udp | straight through the home network | 3.2 / 8.2 | up 19.0 (3.9%); down failed |

- The home network's own upload is far above the overlay's. Plain ssh to the relay's host uploaded 47.7 Mbit/s straight through it.
- Conclusion (inferred): the network path shapes the upload of the disguised TLS connection to that host; download and the same upload inside another tunnel are unaffected.
- Follow-ups, none in scope: try port 443 on another address; another reality target; look for traffic shaping by flow (rate over time, ss on both ends).

## Log
- 2026-12-01 created in backlog (owner: "debug the connection issue")
- 2026-12-01 backlog → in-progress — owner: agent-tp299, branch: tp-299-link-throughput
- 2026-12-01 retitled and rewritten: the field toggle blamed the TUN offloads; the lab on kernel 7.0 shows no offload effect (4 interleaved runs at 100 ms RTT), and the apparent 3x was the outer TCP after a delay switched on under live links (HyStart, ssthresh 16). Sweep: labperf offload, CPU meter, jitter rows, delay before the links come up (heads 38c5faa6 to 87a88884). No fix: the field A/B in Notes decides. Mutation check of the explanation: THINKPOL_LAB_TP299_LATE order reproduces the slow first cells with offloads off (5.4, 1.75 Mbit/s); delay-first removes them (50.5 with offloads on). 6.x kernel untested. Handoff: waiting on the owner's field A/B.
- 2026-12-02 merged master (TP-300, TP-302, TP-303, TP-305); title, goal and acceptance back to the ticket as filed; Notes rewritten into a closing diagnosis (answered, refuted, HyStart, lab table); the window-scaling knob cut from the sweep
- 2026-12-02 lab-gotest ./lab on 87b1e82c, exit 0: the 100 ms row delay-first, on/off/on (TCP 42.6–66.0 a→b, no 2–7 Mbit/s cell); exit 0: one cell with THINKPOL_LAB_TP299_LATE=1 (TCP a→b 4.25, ssthresh 18–33)
- 2026-12-02 nothing asserts in the sweep or labperf, so no mutation to run; the darwin re-apply box left open for TP-301 (tickets/README asks every box ticked before review; the owner moved that question to TP-301)
- 2026-12-02 in-progress → review
- 2026-12-02 checks on 822c5e24: Mac go test ./... exit 0; make lint exit 0; GOOS=linux go vet ./... exit 0; Linux make test exit 2 (internal/dataplane/path TestATryOnALinkOlderThanTheShadowBoundIsJudged/handed_back,_B_dials: 1 of 436 packets lost across the try; not one of TP-307's three, code this branch doesn't touch), rerun exit 0
- 2026-12-02 review → in-progress: style review fixes
- 2026-12-02 criterion reworded by the orchestrator, 2026-12-02: a diagnosis-only ticket; the fixes and their numbers live in TP-303 and TP-304
- 2026-12-02 scope cut: only the 100 ms row was measured, with 1 TCP stream and UDP at 20 Mbit/s; the field data had already moved the question to the path (TP-303) and the relay writer (TP-304), so the rest of the grid (0/25/50 ms, 0.5% loss, 4 streams, UDP at 5 and 50 Mbit/s) was dropped
- 2026-12-02 the darwin re-apply question moved to Out of scope (TP-301) and its box deleted; TP-301's note says so
- 2026-12-02 the sweep renamed for later diagnosis: lab/throughput_test.go, THINKPOL_LAB_THROUGHPUT{,_ROWS,_MODES,_LATE,_HOLD} (earlier Log lines keep the old names); labperf and its env rows in lab/README.md; recv waited for by its "listening" line, not a sleep
- 2026-12-02 lab-gotest ./lab on 202fbedb, exit 0: the renamed sweep, THINKPOL_LAB_THROUGHPUT=1, 100 ms row, tun on (TCP a→b 47.3, b→a 21.8; UDP 0% / 3.2%; a→relay 61.3, relay→a 108.8)
- 2026-12-02 checks: Mac go test ./... exit 0; make lint exit 0; GOOS=linux go vet ./... exit 0; go test -tags lab -run XXX ./lab/... exit 0
- 2026-12-02 in-progress → review
- 2026-12-02 merged into master, moved to done
