---
id: TP-305
title: "Bound the outer stream's unsent buffer"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: M
depends_on: []
refs: [PRD#non-functional-requirements, docs/design/transports.md#transports]
owner: "agent-tp305"
branch: "tp-305-notsent-lowat"
---

## Goal
A reality link keeps only a small amount of data unsent in its outer TCP socket, so a packet queued behind a burst waits in the path layer's queue (where TP-302's lanes and CoDel can act) and not in the kernel. Set TCP_NOTSENT_LOWAT, or the platform's equivalent, on reality sockets.

## Context
Measured in TP-302 (lab, netem with 100 ms round trip):
- At 2–20 Mbit/s the outer TCP held 0.1–1.2 MB unsent under any link queue. That dominated delay under load and kept WireGuard handshakes about 7 s late.
- With the outer buffer capped at 64 KB, at 2 Mbit/s the median ping under load went from 748 to 148 ms and handshakes from 3.4 s late to 0.16 s.
- The cap in TP-302 was the namespace's send buffer, not TCP_NOTSENT_LOWAT, which capped goodput at about 1.4 Mbit/s there; the value has to be measured.

## Scope
- Set it on Linux, on both dialled and accepted reality sockets (the server's accepted ones are handed through the supervisor to a worker).
- Find what macOS offers (and, later, Windows) and write it down; set it where it exists.
- Measure throughput at long round trip and high rate, since too small a value caps throughput; pick the value from the numbers.

## Out of scope
- The writer's per-packet records: TP-304.
- Outer congestion control.

## Acceptance
- [ ] Linux sets it on reality sockets; the macOS and Windows options are written in Notes
- [ ] a lab test at 2 Mbit/s with default kernel buffers where handshakes complete on time and the median ping under load is well below TP-302's figures (720 ms median, about 7 s late)
- [ ] no throughput loss at 100 Mbit/s with 100 ms round trip, against master
- [ ] the chosen value justified by a numbers table in Notes
- [ ] every new test is mutation-checked, the mutations listed in the Log
- [ ] `make lint` and `make test` pass

## Notes
- TP-304 changes the same reality write path; the two can be built in either order.

### Design
- **Where:** reality sets TCP_NOTSENT_LOWAT where a connection becomes a link: in `Dial` after the handshake (internal/dataplane/transport/reality/dialer.go:40), on whatever socket `connect` returned, so a connect retried on a fresh socket (TP-303) gets it too; and in the listener's `admit` (listener.go:420), the one door of every accepted link: a standalone listener's, and a worker's on the descriptor its supervisor's router handed over (`net.FileConn` keeps it a TCP socket). Camouflaged and spliced connections never reach it, so the target's splice keeps the kernel's own behaviour. A socket that refuses the option fails the dial, or is closed instead of becoming a link. The socket call is `transport.SetTCPNotSentLowat` (notsent_unix.go, Linux and macOS; notsent_other.go sets nothing elsewhere).
- **Config:** node.json `notsent_lowat`, `-notsent-lowat`, `THINKPOL_NOTSENT_LOWAT`: bytes, 4096 to 4194304, or 0 for the kernel's default (no setsockopt: Linux then uses the `net.ipv4.tcp_notsent_lowat` sysctl, unbounded by default); out of range exits 78 (node file, environment and flag alike). Default 16384. The device's own transports take it from its config; a server's workers from WorkerConfig (`notsent-lowat`, version 3), so the accepted and dialled links of every space get it. Documented in configuration.md, api-overview.md, api-overview-reference.md, the agent and reality package docs and the pre-controller runbook's key list.
- **macOS:** TCP_NOTSENT_LOWAT exists (0x201 in x/sys/unix) and is set the same way; a unit test on loopback reads it back on both ends (TestTCPNotSentLowatReadsBack, run on a Mac and on Linux), and TestLinksBoundTheirUnsentBytes does so off real reality links. Not measured on a Mac under load.
- **Windows:** nothing to do now: there is no TCP_NOTSENT_LOWAT. The nearest controls are SO_SNDBUF, which caps the bytes in flight too (TP-302's 64 KB stand-in capped 2 Mbit/s goodput at 1.4) and so the rate at a long round trip, and the ideal send backlog (SIO_IDEAL_SEND_BACKLOG_QUERY/CHANGE), which tells an application how much to keep queued to fill the path, not how little. A Windows bound would have to come from the writer itself: write only while the backlog the ISB reports is below a target. Written in notsent_other.go.

### Measurements
`TestNotSentLowatSweep` (lab/notsent_test.go) on TP-302's rig (lab/sendqueue_test.go): device-a's one reality link to server-1, the router's netem shaping both ways to the rate with half the round trip each way and a 100 ms queue, the kernel's default buffers, the product's link queue (CoDel and the WireGuard control lane), 25 s of iperf3 TCP device-a → server-1 across the overlay, pings every 200 ms from the 3rd s, WireGuard's timers at the lab's ÷10 (a rekey every 12 s, retry 0.5 s). "0 (kernel)" is `-notsent-lowat 0`: no setsockopt, master's socket. Runs: 59ac324d (run 1, every bound) and 59ac324d again (runs 2–3, 2/20 Mbit/s in one lab and 100 Mbit/s/LAN in another, at the same time); within each run the bounds interleave. Three values per cell are the three runs; p95 is their median.

| Mbit/s @ RTT | Bound | Goodput Mbit/s | Inner retrans | Ping median (p95) | Handshake late | Unsent mid-run | queue_full / expired / wg_full |
|---|---|---|---|---|---|---|---|
| 2 @ 100 ms | 0 (kernel) | 1.59/1.59/1.57 | 196/196/200 | 718/745/734 ms (1188) | 6.95/6.88/7.20 s | 139/116/116 KiB | 0/59/0, 0/58/0, 0/61/0 |
| 2 @ 100 ms | 8 KiB | 1.64/1.64/1.63 | 21/27/14 | 202/212/223 ms (348) | 0.22/0.29/0.35 s | 3/1/5 KiB | 0/26/0, 0/28/0, 0/14/0 |
| 2 @ 100 ms | **16 KiB** | 1.66/1.65/1.65 | 25/26/24 | 253/236/240 ms (350) | 0.27/0.28/0.50 s | 8/1/0 KiB | 0/29/0, 0/35/0, 0/25/0 |
| 2 @ 100 ms | 32 KiB | 1.68/1.67/1.66 | 21/24/22 | 314/321/285 ms (432) | 0.31/0.35/0.37 s | 23/23/9 KiB | 0/24/0, 0/24/0, 0/23/0 |
| 2 @ 100 ms | 128 KiB (1 run) | 1.69 | 46 | 646 ms (925) | 5.01 s | 89 KiB | 0/48/0 |
| 20 @ 100 ms | 0 (kernel) | 15.96/15.75/15.70 | 1231/1209/1209 | 496/490/490 ms (749) | 6.05/6.66/6.67 s | 874/1116/1109 KiB | 180/0/0, 190/0/0, 190/0/0 |
| 20 @ 100 ms | 8 KiB | 16.16/16.33/16.23 | 8/10/10 | 140/136/117 ms (178) | 0.19/0.16/0.14 s | 0/0/0 KiB | 0/8/0, 0/10/0, 0/10/0 |
| 20 @ 100 ms | **16 KiB** | 16.32/16.31/16.29 | 11/10/9 | 147/116/137 ms (184) | 0.20/0.14/0.16 s | 14/1/3 KiB | 0/11/0, 0/10/0, 0/9/0 |
| 20 @ 100 ms | 32 KiB | 16.24/16.27/16.17 | 8/7/9 | 149/115/139 ms (187) | 0.21/0.14/0.16 s | 30/0/3 KiB | 0/8/0, 0/7/0, 0/9/0 |
| 20 @ 100 ms | 128 KiB (1 run) | 16.73 | 9 | 213 ms (250) | 0.22 s | 98 KiB | 0/9/0 |
| 100 @ 100 ms | 0 (kernel) | 54.74/73.59/81.02 | 889/900/1932 | 101/102/135 ms (163) | 0.13/0.21/0.14 s | 0/0/10 KiB | 887/2/0, 900/0/0, 1932/0/0 |
| 100 @ 100 ms | 8 KiB | 78.04/77.90/76.28 | 109/398/117 | 105/105/104 ms (122) | 0.11/0.11/0.12 s | 0/0/0 | 106/3/0, 395/3/0, 114/3/0 |
| 100 @ 100 ms | **16 KiB** | 74.63/78.78/74.39 | 84/120/133 | 112/110/110 ms (127) | 0.11/0.12/0.11 s | 0/0/0 | 83/1/0, 118/2/0, 131/2/0 |
| 100 @ 100 ms | 32 KiB | 73.47/74.83/73.39 | 60/548/1330 | 101/114/102 ms (126) | 0.13/0.12/0.11 s | 0/0/0 | 59/1/0, 546/2/0, 1328/2/0 |
| 100 @ 100 ms | 128 KiB (1 run) | 74.14 | 1303 | 102 ms (141) | 0.14 s | 4 KiB | 1303/0/0 |
| 1000 @ 1 ms | 0 (kernel) | 126.64/121.11/103.81 | 44/42/40 | 8/8/9 ms (12) | 0.01 s | 0 | 0/44/0, 0/42/0, 0/40/0 |
| 1000 @ 1 ms | 8 KiB | 119.39/112.06/113.63 | 43/43/43 | 8/9/8 ms (12) | ≤0.01 s | 0 | 0/43/0 ×3 |
| 1000 @ 1 ms | **16 KiB** | 122.31/113.88/113.44 | 40/42/44 | 8/8/8 ms (11) | 0.01 s | 0 | 0/40/0, 0/42/0, 0/44/0 |
| 1000 @ 1 ms | 32 KiB | 118.71/99.95/115.54 | 47/40/44 | 8/10/8 ms (13) | 0.01 s | 0 | 0/47/0, 0/40/0, 0/44/0 |
| 1000 @ 1 ms | 128 KiB (1 run) | 132.65 | 42 | 8 ms (10) | 0.01 s | 0 | 0/42/0 |

- **The value: 16 KiB, one fixed value; no rule needed.** TCP_NOTSENT_LOWAT bounds only the bytes not yet sent, never the bytes in flight, so it doesn't cap throughput at a long round trip the way TP-302's send-buffer stand-in did: no bound measured lost goodput in any cell (2 Mbit/s goodput rose from 1.57–1.59 to 1.63–1.69). What it adds is at most its size at the path's rate to a packet's wait: 16 KiB is 65 ms at 2 Mbit/s, 6.5 ms at 20. At 2 Mbit/s 8 KiB measured about 30 ms better than 16 KiB (202–223 against 236–253 ms) and 32 KiB about 60 ms worse; at 20 Mbit/s, 100 Mbit/s and on the LAN 8–32 KiB measured the same. 16 KiB over 8 KiB: the writer must refill the socket before its unsent bytes run out (Linux wakes the writer once they fall below half the bound), and that margin halves with 8 KiB: today's writer is CPU-bound at about 75 Mbit/s here and 120 on the LAN (nothing stays unsent at 100 Mbit/s or on the LAN even with the kernel's own bound), but TP-304's coalescing measured it about 3.5 times faster, where 8 KiB at LAN rates is a refill every few tens of microseconds. TP-304 should re-run the 1000@1ms cell with 8/16/32 KiB on top of coalescing.
- At 128 KiB the 2 Mbit/s cell is back to TP-302's figures (646 ms, a handshake 5 s late): the bound must stay well under WireGuard's retry at the slowest rate meant to work.
- The 100 Mbit/s kernel cells spread 55–81 Mbit/s (TP-302 saw 37–82), the bounded ones 73–79: the kernel's own bound lets the link queue tail-drop in bursts (887–1932 queue_full against 83–133).

### Interplay
- **TP-302's queue now holds what the kernel did.** With 16 KiB at 2 Mbit/s CoDel drops 25–35 packets a run against 58–61 with the kernel's bound (the standing queue is now the link's, which CoDel keeps short, and the inner TCP sees 24–26 retransmits instead of 196–200); at 20 Mbit/s the tail drops (180–190) give way to 9–11 CoDel drops; at 100 Mbit/s tail drops fall from 887–1932 to 83–133. `path.wg_control_queue_full` stayed 0 in every cell: the WireGuard control lane never filled, and handshakes now complete on time where they took 6–7 s.
- TP-302's two asserting cells keep the kernel's own bound (`-notsent-lowat 0`), so they measure what their bounds were set from; TestNotSentLowatUnderSaturation is the product's cell.
- **TP-303:** the resent share is read per connection from TCP_INFO and the bound doesn't touch it; in the sweep no cell tried a redial (resent ≤ 0.76 %).

### The lab tests' assertions
- `TestNotSentLowatUnderSaturation`: 2 Mbit/s, 100 ms, the kernel's default buffers, the product's bound, 30 s: at least 2 handshakes, each within 1 s of falling due (two retries at the lab's scale), and a median round trip under load of at most 400 ms (TP-302: 720 ms). THINKPOL_LAB_TP305_LOWAT=0 runs it with the kernel's own bound, which fails both.
- `TestNotSentLowatKeepsThroughput` (long stream): 100 Mbit/s, 100 ms, 3 uploads of 20 s with the product's bound interleaved with 3 with the kernel's own; the bounded median keeps at least 85 % of the kernel's median (the kernel's own runs spread 55–81).

## Log
- 2026-12-02 created in backlog (owner gave the go)
- 2026-12-02 backlog → in-progress — owner: agent-tp305, branch: tp-305-notsent-lowat
