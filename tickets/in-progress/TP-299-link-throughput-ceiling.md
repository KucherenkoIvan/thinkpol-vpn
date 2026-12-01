---
id: TP-299
title: "Linux device TCP collapse blamed on TUN offloads: not reproduced in the lab, settle it with an interleaved field A/B"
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
Decide whether the overlay TUN's offloads on Linux (wireguard-go's virtio-net header path: TSO and GSO split on read, TCP and UDP GRO on write) slow TCP through a device, and fix it if they do. A field toggle suggested they do; the lab, on the same kernel, shows they don't, and shows how a before/after toggle can mislead. What remains is a field measurement that can tell the two apart.

## Scope
- Reproduce in the lab: a device and a container-mode relay, netem 50 ms each way, TCP and UDP both ways through a device's TUN, offloads as wireguard-go sets them and off (`labperf offload`), interleaved.
- Name the mechanism with file:line, or say why there is none.
- If the offloads are to blame: fix it (drive them correctly, or create the TUN without them), with a lab test that fails on today's code. If not: the field protocol that decides it.

## Out of scope
- The reality upload slowdown on some networks (Notes): network-side, measured only.
- The udp transport's MTU blackhole (Notes): a follow-up ticket.
- The outer TCP's congestion control (Notes, "Lab artifact"): a follow-up if the field shows it matters.

## Acceptance
- [x] lab reproduction attempted on kernel 7.0, offloads on and off interleaved, numbers in Notes
- [x] mechanism: the lab's apparent offload effect named (outer TCP after a delay switched on under live links); no offload mechanism found in the read or write path
- [ ] the interleaved field A/B (Notes) run on the Linux device; fix or close decided from it
- [ ] if it shows an offload effect: fix, a lab test that fails on today's code, mutations listed
- [ ] a 6.x kernel data point (untested)

## Context
Measured on 2026-12-01 on a real mesh, iperf3 through the overlay.

- **A Linux device on kernel 7.0 (Ubuntu 26.04), reality:** `thinkpol0` came up with tcp-segmentation-offload and scatter-gather on (wireguard-go's `wgtun.CreateTUN`, internal/dataplane/tun/tun_linux.go:20, sets IFF_VNET_HDR and TUNSETOFFLOAD). The router reads batches with 16 bytes of headroom (internal/dataplane/router/router.go:20-30, 186-196); egress writes go through internal/dataplane/router/egress.go.
  - TCP to the device: 1.6 Mbit/s down, 1.8-2.4 up; with `-M 1000`: 0.13.
  - UDP: 20 Mbit/s down with 0% loss, 6.9 up.
  - Status: `dropped: path.queue_full 14349`.
  - After `ethtool -K thinkpol0 tso off gso off gro off sg off`: TCP down 19.1, up 4.3-5.8. One before/after pair, in that order; the device's machine was also carrying other load that day.
- **The relay (a Linux server in container mode, kernel 6.8, the same code):** TCP through its TUN reached 98 up / 42 down from a macOS device.
- **macOS devices:** utun has no offloads.

## Notes

### Lab results (kernel 7.0, netem 50 ms each way on the router, TCP 1 stream for 10 s, UDP offered at 20 Mbit/s)
`THINKPOL_LAB_TP299=1 THINKPOL_LAB_TP299_ROWS=100ms THINKPOL_LAB_TP299_MODES=on,off,... make lab-gotest PKG=./lab RUN=TestLinkThroughputUnderDelay`. Mbit/s; "on" is the TUN as wireguard-go creates it (sg, tso, gso, gro on), "off" is `ethtool -K` of all four on both devices.

| Run (head) | When the delay went on | Cells in order | TCP a→b | TCP b→a | UDP a→b loss | TCP a→relay / relay→a |
|---|---|---|---|---|---|---|
| 38c5faa6 | under live links | on | 7.1 | 7.7 | 40% | 38.7 / 29.1 |
| | | off | 20.9 | 19.4 | 0% | 73.9 / 53.6 |
| 41fd37c7 | under live links | off | 5.4 | 20.4 | 40.7% | 32.2 / 65.8 |
| | | on | 19.3 | 20.9 | 0% | 61.7 / 82.5 |
| | | off | 26.0 | 23.9 | 0% | 98.8 / 79.5 |
| | | on | 51.6 | 45.9 | 0% | 60.5 / 106.5 |
| 41fd37c7, 5 ms jitter | re-applied under live links | off | 1.75 | 3.7 | 34.1% | 42.4 / 48.9 |
| | | on | 31.4 | 27.7 | 0% | 40.2 / 39.2 |
| | | off | 33.3 | 21.1 | 0% | 47.0 / 39.7 |
| | | on | 31.4 | 30.7 | 0% | 35.1 / 42.4 |
| 87a88884 | before the links came up | on | 50.5 | 49.7 | 0% | 105.0 / 73.8 |
| | | off | 39.6 | 50.1 | 0% | 91.6 / 88.1 |
| | | on | 54.4 | 49.2 | 0% | 62.9 / 72.4 |
| | | off | 52.0 | 49.6 | 0% | 60.7 / 100.5 |

- Device-a's thinkpol CPU per Mbit/s, last run: TCP a→b 1.07 / 1.24 / 1.05 / 1.10 % of a core per Mbit/s (on, off, on, off), relay→a 1.26 / 1.17 / 1.27 / 1.11. Equal within noise; peak RSS grows with the run, not with the mode (45 → 69 MiB over the four).
- Also no on/off difference with the lab held and probed by hand at steady state: IPv6 overlay; classic ECN negotiated; AccECN (`tcp_ecn=3`); 2% CE marks (both collapse alike); random IPv4 ids on the sender (as a macOS sender's); a receiver dropping conntrack-invalid packets; one end on and the other off (as with a macOS peer); a 25 Mbit/s underlay; UDP 20 Mbit/s both ways.
- Drops seen in the lab are the sender's link send queue (`path.queue_full` equals the link's own `queue_full`); never the Bind's receive queue, `router.read_errors`, `too_large` or the TUN's own counters.
- Not tested: a 6.x kernel.

### No offload mechanism in the code
- Read: wireguard-go reads one virtio frame per syscall into a 64 KiB buffer and splits a TSO frame into the router's batch (`r.tun.BatchSize()`, 128, of `readOffset+MaxPacket` = 8208-byte buffers: internal/dataplane/router/router.go:186-196). A 64 KiB frame at MSS 1000 is 66 segments, under 128; one that wasn't would count `router.read_errors` (router.go:210-211), zero in every run.
- Headroom: 16 bytes on read (router.go:26-28) and the WireGuard device's 16-byte offset on write, both above the 10-byte virtio header.
- Write: egress.go hands the WireGuard device's batch to the TUN whole (egress.go:203); GRO coalesces in place within the device's 64 KiB buffers and counts before the write (egress.go:190-199).

### Lab artifact: a delay switched on under live links
In the first cells after netem's delay went on, device-a's outer TCP to the relay (the reality link) had `cwnd:100 ssthresh:16 rtt:100.4` and no retransmits; later the same socket had `cwnd:536 ssthresh:528` and the overlay ran 40-60 Mbit/s. The RTT jump ended cubic's slow start early (HyStart), and growth from ssthresh 16 at 100 ms takes tens of seconds: about 40 s of 2-7 Mbit/s TCP and 30-40% UDP loss at 20 Mbit/s, with the TUN's offloads on or off. The first run measured "on" in that window and "off" after it. The sweep now applies its first delay before the agents start (`THINKPOL_LAB_TP299_LATE=1` restores the old order).

Field relevance (inferred): a reality link whose RTT rises mid-life (a path change, another VPN coming up, bufferbloat) can sit at a low ssthresh for a while, and a single before/after toggle can't tell that from a fix.

### Field A/B that would decide it
On the Linux device, with its machine otherwise idle, iperf3 from a macOS device to the Linux device's overlay address, 10 s each:
1. Record the reality link's outer TCP before and after each run: `ss -tin '( dport = :443 or sport = :443 )'` (cwnd, ssthresh, rtt, retrans).
2. Record `thinkpol status` (router and path counters, per-link `queue_full`), `ip -s -s link show thinkpol0` and `nstat -az TcpExtTCPOFODrop TcpInCsumErrors TcpExtTCPBacklogDrop TcpExtTCPRcvQDrop` before and after each run.
3. Alternate at least three times: offloads as created (`ethtool -K thinkpol0 sg on tso on gso on gro on`), then off (`ethtool -K thinkpol0 tso off gso off gro off sg off`), down and up each time, plus `-M 1000` down in each mode.
4. An offload effect is real if every "on" run is slower than both neighbouring "off" runs, with the outer TCP's ssthresh comparable.

If it is real, the lab is missing what the field has (a macOS sender, a real underlay's loss and reordering); the lab test to write then needs those, e.g. netem loss 0.1% with 5 ms jitter on the underlay and a sender with no offloads and no pacing.

### Upload through reality slowed on some networks
Measurements only, from a macOS device to the relay's overlay address (iperf3), 2026-12-01:

| Transport | Path | TCP up / down (Mbit/s) | UDP at 20 Mbit/s, up / down |
|---|---|---|---|
| reality | inside another VPN's tunnel | 98 / 42 | up 3% loss; down 0% |
| reality | straight through the home network | 8.6 / 98.6 | up 14.1 (26% loss); down 20 (0%) |
| udp | inside another VPN's tunnel | 22 / 15 | up 19.7 (0%); down 2.7 (56%) |
| udp | straight through the home network | 3.2 / 8.2 | up 19.0 (3.9%); down failed |

- The home network's speed test shows about 300 Mbit/s up. Plain ssh to the relay's host uploaded 47.7 Mbit/s straight through it.
- Conclusion (inferred): the network path shapes the upload of the disguised TLS connection to that host; download and the same upload inside another tunnel are unaffected.
- Follow-ups, none in scope: try port 443 on another address; another reality target; look for traffic shaping by flow (rate over time, ss on both ends).

### Follow-up: the udp transport's MTU blackhole
On the udp transport the Linux device's overlay MTU is 1320, but only packets of 1288 bytes or less pass (DF ping), while the underlay carries about 1448. TCP with the default MSS stalls at 0 up; with `-M 1000` it gets 2.3 Mbit/s. A separate bug, to be filed; not fixed here.

## Log
- 2026-12-01 created in backlog (owner: "debug the connection issue")
- 2026-12-01 backlog → in-progress — owner: agent-tp299, branch: tp-299-link-throughput
- 2026-12-01 retitled and rewritten: the field toggle blamed the TUN offloads; the lab on kernel 7.0 shows no offload effect (4 interleaved runs at 100 ms RTT), and the apparent 3x was the outer TCP after a delay switched on under live links (HyStart, ssthresh 16). Sweep: labperf offload, CPU meter, jitter rows, delay before the links come up (heads 38c5faa6 to 87a88884). No fix: the field A/B in Notes decides. Mutation check of the explanation: THINKPOL_LAB_TP299_LATE order reproduces the slow first cells with offloads off (5.4, 1.75 Mbit/s); delay-first removes them (50.5 with offloads on). 6.x kernel untested. Handoff: waiting on the owner's field A/B.
