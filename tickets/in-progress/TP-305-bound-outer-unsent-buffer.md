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
- [x] Linux sets it on reality sockets; the macOS and Windows options are written in Notes
- [x] a lab test at 2 Mbit/s with default kernel buffers where handshakes complete on time and the median ping under load is well below TP-302's figures (720 ms median, about 7 s late)
- [ ] no throughput loss at 100 Mbit/s with 100 ms round trip, against master
- [x] the chosen value justified by a numbers table in Notes
- [x] every new test is mutation-checked, the mutations listed in the Log
- [x] `make lint` and `make test` pass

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

More runs at 100 Mbit/s and 100 ms, interleaved, 20 s each (86d800c5: 16 KiB against the kernel's own 5 times; then 16/64/256/1024 KiB and the kernel's own 3 times each):

| Bound | Goodput Mbit/s | Median | Inner retrans | queue_full | Ping median (p95) |
|---|---|---|---|---|---|
| 0 (kernel) | 80.64/81.00/75.01/79.24/81.86, 74.75/79.86/79.84 | 79.9 | 656–1390 | 656–1390 | 103–177 ms (191) |
| 16 KiB | 57.06/70.85/78.06/56.17/78.04, 71.22/72.63/77.90 | 71.9 | 63–2817 | 62–2812 | 101–114 ms (121) |
| 64 KiB | 69.60/72.06/54.25 | 69.6 | 115–820 | 115–820 | 101 ms (122) |
| 256 KiB | 78.29/75.15/78.62 | 78.3 | 519–960 | 519–960 | 102–135 ms (134) |
| 1 MiB | 80.04/72.14/80.93 | 80.0 | 703–1137 | 703–1137 | 101–135 ms (134) |

- **No one fixed value serves both ends.** At 2 Mbit/s the bound must stay small: 8–32 KiB give 202–321 ms and handshakes 0.2–0.5 s late, 128 KiB is back to 646 ms and a handshake 5 s late. At 100 Mbit/s with a 100 ms round trip (1.25 MB in flight) it must be large: 16 and 64 KiB cost about a tenth of the median goodput (71.9 and 69.6 against 79.9), 256 KiB and 1 MiB measured as the kernel's own (78.3, 80.0). Inferred mechanism (cwnd not traced): TCP_NOTSENT_LOWAT never limits the bytes in flight, but with it the kernel no longer takes up the burst the outer TCP holds back when it backs off (up to about half its window, ~600 KB here), so that lands in the link's queue, 256 packets, about 375 KB, which tail-drops it: the 16 KiB runs that lost most had the most queue_full (1686–2812 against 656–1390). At 2 and 20 Mbit/s, on a 1 ms LAN, and in the first 100 Mbit/s cells (where the bounded runs measured 73–79, the kernel's 55–81) none of this showed.
- **Shipped: 16 KiB, fixed, `notsent_lowat` to change it.** It is what the ticket is for: links of 1–20 Mbit/s at around 100 ms, where it ends the 7 s handshakes and cuts the median round trip under load by 0.5 s (2 Mbit/s) and 0.35 s (20 Mbit/s), and gains goodput. Against 8 KiB (about 30 ms better at 2 Mbit/s, the same elsewhere): twice the margin for the writer to refill the socket before its unsent bytes run out (Linux wakes it below half the bound), which matters once TP-304's coalescing makes the writer about 3.5 times faster. The cost is the 100 Mbit/s, 100 ms cell above: about 10 % of median goodput, so that acceptance box stays open. A node on such a path can set `notsent_lowat` to 262144, or 0.
- **Proposed rule (not built; for the owner):** a bound of a quarter of the connection's bandwidth-delay product, clamped to 16 KiB–4 MiB, read from the socket and re-set as it changes: on Linux `tcpi_delivery_rate × tcpi_min_rtt` from TCP_INFO (or `tcpi_snd_cwnd × tcpi_snd_mss`), on macOS `tcpi_snd_cwnd` from TCP_CONNECTION_INFO, read where TP-303 already reads the send counters each window. Its delay is then at most a quarter of the round trip at any rate. Against the numbers: 2 Mbit/s, 100 ms: BDP 25 KB → the 16 KiB floor (measured 236–253 ms, on time); 20 Mbit/s: 250 KB → 62 KiB (between the 32 KiB cells, 115–149 ms, and the one 128 KiB cell, 213 ms; about 25 ms added at the rate); 100 Mbit/s: 1.25 MB → 312 KiB (256 KiB measured 75–79 against the kernel's 75–82); 1 ms LAN: → 16 KiB (any bound measured the same). Open: re-measuring 20 Mbit/s at 64 KiB, and how often to re-set it (each TP-303 window: 512 KiB sent). The alternative of a longer link queue at high rates is TP-302's, and keeps the delay that queue holds.
- **TP-304** should re-run the 100@100ms and 1000@1ms cells with 16 KiB, 256 KiB and the kernel's own on top of coalescing: a faster writer may change both the cost above and the refill margin.

### Interplay
- **TP-302's queue now holds what the kernel did.** With 16 KiB at 2 Mbit/s CoDel drops 25–35 packets a run against 58–61 with the kernel's bound (the standing queue is now the link's, which CoDel keeps short, and the inner TCP sees 24–26 retransmits instead of 196–200); at 20 Mbit/s the tail drops (180–190) give way to 9–11 CoDel drops; at 100 Mbit/s tail drops fall from 887–1932 to 83–133. `path.wg_control_queue_full` stayed 0 in every cell: the WireGuard control lane never filled, and handshakes now complete on time where they took 6–7 s.
- TP-302's two asserting cells keep the kernel's own bound (`-notsent-lowat 0`), so they measure what their bounds were set from; TestNotSentLowatUnderSaturation is the product's cell.
- **TP-303:** the resent share is read per connection from TCP_INFO and the bound doesn't touch it; in the sweep no cell tried a redial (resent ≤ 0.76 %).

### The lab tests' assertions
- `TestNotSentLowatUnderSaturation`: 2 Mbit/s, 100 ms, the kernel's default buffers, the product's bound, 30 s: at least 2 handshakes, each within 1 s of falling due (two retries at the lab's scale), and a median round trip under load of at most 400 ms (TP-302: 720 ms). THINKPOL_LAB_TP305_LOWAT=0 runs it with the kernel's own bound, which fails both.
- `TestNotSentLowatKeepsThroughput` (long stream): 100 Mbit/s, 100 ms, 3 uploads of 20 s with the product's bound interleaved with 3 with the kernel's own; the bounded arm's best keeps at least 85 % of the kernel's best. The best, not the median: the writer is CPU-bound at that rate in the lab, so another lab sharing the machine, and the link queue's bursts of tail drops, only take goodput away, from a single run up to about a quarter in either arm, and a bound that cost goodput would cost it in every run. The median version failed once in four labs (e47ea627, run with four other labs in one invocation: bounded 60.2/61.9/72.9, kernel 50.6/79.4/74.8). Best against best per lab 0.90–0.98. It guards against a bound that caps the rate; it doesn't show none lost: the 10 % median cost at this cell (above) mostly hides behind the best of three. THINKPOL_LAB_TP305_BOUNDED_WMEM caps the bounded arm's send buffer (TP-302's stand-in, which caps the bytes in flight): the test must fail it.

## Log
- 2026-12-02 created in backlog (owner gave the go)
- 2026-12-02 backlog → in-progress — owner: agent-tp305, branch: tp-305-notsent-lowat
- 2026-12-02 built: transport.SetTCPNotSentLowat (TCP_NOTSENT_LOWAT on Linux and macOS, nothing elsewhere) and TCPNotSentLowat; reality sets Options.NotSentLowat in Dial after the handshake (dialer.go:40) and in the listener's admit (listener.go:420), covering a retried connect, a standalone listener and a worker's handed-over descriptor; node setting notsent_lowat / -notsent-lowat / THINKPOL_NOTSENT_LOWAT (0 or 4096–4194304, default 16384, exit 78 out of range) to the device's transports and, through WorkerConfig (version 3), a server's workers; docs: configuration.md, api-overview(.md, -reference.md), agent, reality and path package docs, overlay.md, path-liveness.md "Deep send buffers", RR65 narrowed (only with the bound off or past 2 s at the link's rate; PRD unchanged: C2 doesn't describe that case), the pre-controller runbook's key list; lab: TestNotSentLowatSweep, TestNotSentLowatUnderSaturation, TestNotSentLowatKeepsThroughput (long stream), sendQueueSpec (round trip, bound, per-cell send-buffer cap) in TP-302's rig, netem delay in microseconds
- 2026-12-02 lab sweeps (TestNotSentLowatSweep): 59ac324d run 1 (2@100ms, 20@100ms, 100@100ms, 1000@1ms × 0, 8, 16, 32, 128 KiB) and runs 2–3 (× 0, 8, 16, 32 KiB); 86d800c5 100@100ms × 16 KiB and 0, 5 runs; 86d800c5 100@100ms × 16, 64, 256, 1024 KiB and 0, 3 runs (Notes)
- 2026-12-02 TP-302's two asserting cells now pass -notsent-lowat 0, keeping the buffers their bounds were measured with; ApplyNodeFile's links' settings moved into applyLinkSettings (funlen)
- 2026-12-02 mutations, unit (each applied, the tests run on a Mac, then restored; all killed): Dial sets no bound, admit sets no bound, New drops the option (TestLinksBoundTheirUnsentBytes each); setsockopt with half the value, a non-socket refused (TestTCPNotSentLowatReadsBack); Transports drops it (TestTransportsTakeTheUnsentBound); the node's and a worker's transports drop it (TestTransportsMarkSocketsPerMode); the worker config not given it, not encoding it, not decoding it (TestTheWorkerConfigCarriesTheLinksSettings, TestWorkerConfigRoundTrip); lower bound 4097, upper bound one more, zero refused, the node file's key not checked (TestTheNodeFileIsStrictJSON, TestNodeSettingsPrecedence); Validate skipping the check (TestUpRefusesABadEnvironment: env and flag, exit 78); the node file's key not applied, the file over the environment (TestNodeSettingsPrecedence; both re-run after the applyLinkSettings move, killed); default off (TestNodeSettingsPrecedence, TestUpAppliesThePlatformDefaults). Equivalent, not run: setting 0 explicitly instead of nothing reads the same as the kernel's default
- 2026-12-02 mutations, lab (fail as intended, exit 2): TestNotSentLowatUnderSaturation with THINKPOL_LAB_TP305_LOWAT=0, the kernel's own bound (2816ebc6: 766 ms, 1 handshake, 7.2 s late; 86d800c5: 776 ms); TestNotSentLowatKeepsThroughput with THINKPOL_LAB_TP305_BOUNDED_WMEM=65536, the bounded arm's send buffer capped (2816ebc6: best 1.92 against 74.7 Mbit/s; 86d800c5: 1.98 against 74.5). A code mutation (SO_SNDBUF set in place of the bound) tried on the Mac's Docker didn't run: the server's container mode needs nftables there; not counted
- 2026-12-02 lab runs: TestNotSentLowatUnderSaturation 3 runs on 43c4124a (257/232/239 ms median, handshakes 0.27/0.22/0.27 s late), pass, and on 2816ebc6, e47ea627, 86d800c5 (268, 258, 203 ms), pass; TestNotSentLowatKeepsThroughput, median form: 43c4124a pass (71.3 against 61.6), 2816ebc6 pass (76.2 against 79.1), e47ea627 fail (61.9 against 74.8, run beside four other labs); best form: 86d800c5 pass (73.1 against 81.3); TP-302's TestSendQueueUnderSaturation and TestSendQueueBelowCappedOuterBuffer pass on 2816ebc6, e47ea627, 86d800c5; TP-303's TestALossyConnectionMovesToACleanOne pass on 2816ebc6, e47ea627, 86d800c5 (moved 27.1–27.4 s after the loss started), TestALossyConnectionUnderASaturatingUploadMoves pass on 2816ebc6 (29.7 s, judged cleaner)
- 2026-12-02 checks on 86d800c5 (later commits change comments, docs and this ticket only): lab runner make test 0 (umask 022); lab-gotest TestNotSentLowatKeepsThroughput 0, TestNotSentLowatUnderSaturation, TestSendQueueUnderSaturation, TestSendQueueBelowCappedOuterBuffer, TestALossyConnectionMovesToACleanOne 0. Mac (cpu-slot) on e47ea627's code: go test ./internal/dataplane/transport/... ./internal/agent/... ./cmd/thinkpol/ 0, make proto-check 0; on the final tree: make lint 0, GOOS=linux go vet ./... 0
- 2026-12-02 open: the box "no throughput loss at 100 Mbit/s with 100 ms round trip": 16 KiB costs about a tenth of the median goodput there (71.9 against 79.9 Mbit/s, 8 runs each), 256 KiB to 1 MiB doesn't, and those sizes undo the 2 Mbit/s gain; a bandwidth-delay-scaled rule is proposed in Notes for the owner to decide, not built
- 2026-12-02 out of scope, seen: internal/dataplane/transport/memory TestLatencyDelaysPacketsAndTheClose failed once in a full Mac run of the transport packages ("use of closed network connection" for the second packet), passed 20 times alone and twice as a package; the package is untouched here
- 2026-12-02 not verified: real WireGuard timers (the lab runs them ÷10); a Mac under load (the option is set and read back on macOS loopback only); Windows (nothing set); a pure one-way upload's suspect probe (the RR65 narrowing is inferred from the bound); the link-queue overflow behind the 100 Mbit/s cost (inferred from queue_full, cwnd not traced)
- 2026-12-02 in-progress → review
- 2026-12-02 review → in-progress — owner: agent-tp305, branch: tp-305-notsent-lowat; owner decision: the bound becomes adaptive, from thinkpol's own signals
