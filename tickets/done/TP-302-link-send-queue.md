---
id: TP-302
title: "Link send queue: protect WireGuard handshakes, bound time in queue"
milestone: M3
area: dataplane/path
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [PRD#non-functional-requirements, docs/design/overlay.md#data-plane-every-node-one-binary]
owner: "agent-tp302"
branch: "tp-302-send-queue"
---

## Goal
A saturated link keeps WireGuard's handshakes moving and keeps the time a packet waits in its send queue bounded. Today each link has one 256-packet tail-drop queue for every packet frame (internal/dataplane/path/link.go), with no byte or time limit: at 2–5 Mbit/s and 70–130 ms that is 10–14 times the path's bandwidth-delay product, so inner TCP sees up to about a second of extra delay before a burst of drops. WireGuard's handshake messages and keepalives go through Bind.Send into that same queue (path/bind.go), so they wait behind it and are tail-dropped with data; only the path's own probes have a lane of their own.

## Scope
- WireGuard handshake messages (types 1–3: initiation, response, cookie reply) go into a small priority lane with a cap and a drop counter of its own, served after probes and before data. A flood of initiations must not starve probes. Decide whether keepalives (empty data messages) can be told apart cheaply, and whether they join the lane.
- Drop packets that have waited longer than a bound, at dequeue: a fixed cap (100–200 ms) or CoDel (target 5 ms, interval 100 ms), picked by measurement, and counted apart from tail drops. `path.queue_full` keeps its meaning, or is renamed cleanly with the status and API docs.
- Lab measurement, short runs: netem at 2, 5, 20 and 100 Mbit/s with 100 ms round trip, one reality link, a saturating iperf3 TCP plus a ping, and rekeys. Master against the change for goodput, ping round trip under load, inner retransmits, handshake drops and time to complete a handshake; also a smaller QueueLen (32 or 64) alone, as the cheap baseline.

## Out of scope
- The write path (record sizes, batching), the outer congestion control and TCP_NOTSENT_LOWAT: separate experiments, on hold.
- The udp transport's MTU: TP-300.
- The reality link's throughput ceiling: TP-299.

## Acceptance
- [x] handshake messages bypass the data queue through a capped lane with its own drop counter; probes still go first (unit test)
- [x] the keepalive decision is written in Notes, with the reason
- [x] packets that waited past the bound are dropped at dequeue and counted apart from tail drops (unit test); the status and API docs name the counters (internal/dataplane/path/doc.go "Send queue", path.Counters and LinkStatus; the local API's counters map carries the node's totals, its Link message each link's own, documented in localapi.proto and docs/design/api-overview-reference.md)
- [x] the numbers table (master, smaller QueueLen alone, the change) is in Notes, and the chosen time bound is justified by it
- [x] a lab test asserts, under a capped outer buffer, that handshakes complete under saturation and that the round trip under load stays under a stated bound (TestSendQueueBelowCappedOuterBuffer); with the kernel's default buffers, where handshakes wait behind the outer TCP under any queue, a lab test asserts the round trip and the inner retransmits under bounds the legacy queue fails (TestSendQueueUnderSaturation)
- [x] every new test is mutation-checked, the mutations listed in the Log
- [x] `make lint` and `make test` pass

## Notes
- Field evidence: about 49k `path.queue_full` drops on one congested link.

### Design
- **Lanes** (internal/dataplane/path/link.go `send`, `next`): probes, replies and close notices first; then the WireGuard control lane, handshake messages and keepalives (32 entries); then packets (QueueLen, 256). The writer takes at most 4 handshake frames in a row while packets wait: anything can be shaped like a handshake message, so a flood of them slows packets to a fifth and never stops them, and never delays a probe (unit test). Relayed frames are classified too, V1 frames included: a relay's lane carries other peers' handshakes.
- **Keepalives: in the lane.** Cheap to tell apart: a WireGuard keepalive is a data message of exactly 32 bytes (empty plaintext, header and tag), and every data message that carries an IP packet is at least 64 (the plaintext pads to 16). They are rate-limited by WireGuard (at most one per peer per 10 s), tiny, and their loss makes a peer that got data but sees no reply start a new handshake 15 s later; in the lane they cost nothing.
- **Time in queue: CoDel** (`codel.go`, RFC 8289's dequeue, target 5 ms, interval 100 ms, the last packet waiting never dropped), counted as `path.queue_expired` (Counters.QueueExpired); tail drops stay `path.queue_full`, now packets and probes only; a full WireGuard control lane is `path.wg_control_queue_full` (named `path.handshake_queue_full` before review: it carries keepalives too). Each link's own three are on LinkStatus and the local API's Link. Chosen over a fixed cap from the sweep below: lower median round trip under load than the 150 ms cap in all six 2–5 Mbit/s pairs (713/740/594/630 ms against 774/772/762/771 with today's kernel buffers; 148/135 against 216/185 with the outer buffer capped), equal goodput at 2 Mbit/s, about 8% less at 5 Mbit/s with today's kernel buffers (3.90/3.93 against 4.23/4.23); it needs no rate to tune, where a fixed cap above the queue's own drain time is a no-op (150 ms is more than 256 packets take above about 20 Mbit/s). 100 Mbit/s cells were too noisy to rank (goodput 37–77 Mbit/s for one policy across runs).
- **The legacy queue, the lab's baseline:** `path.Options.LegacyQueue` (n > 0: one tail-drop queue of n packets for every packet frame, no WireGuard control lane, no CoDel). The library reads no environment: the composition root (cmd/thinkpol, `up` and `worker`) sets it, through agent.WorkerHost.PathLegacyQueue, from `THINKPOL_LAB_PATH_LEGACY_QUEUE=<n>` in a lab node only (`THINKPOL_LAB=1`, as the kill switch's lab timing), refusing values outside 1–65536 there; LegacyQueue set with QueueLen, or negative, is refused by path. A server's workers don't see it (the supervisor gives them an environment of their own); the lab sets it on device-a, the uploading end.

### Lab measurements
`TestSendQueueUnderSaturation` (lab/sendqueue_test.go): device-a's one reality link to server-1 (container mode), the router's netem shaping both directions to the rate with 50 ms each way (100 ms round trip) and a queue of 100 ms; 25 s of iperf3 TCP device-a → server-1 across the overlay, pings every 200 ms from the 3rd s, WireGuard's timers at the lab's ÷10 (a rekey due every 12 s). Goodput is the receiver's; retrans the inner TCP's; "late" is how long after falling due (12 s after the previous) the latest handshake completed, the time to complete one; "notsent" the outer TCP's unsent bytes mid-run (`ss`). One run per cell.

Today's kernel buffers, final code (2f5e7c7d; `THINKPOL_LAB_TP302_SWEEP=1`). taildrop = master's queue, taildrop64 = QueueLen 64 alone, default = this change:

| Mbit/s | Queue | Goodput | Retrans | Ping median / p95 | Ping loss | Late | Outer notsent | queue_full / expired / handshake_full |
|---|---|---|---|---|---|---|---|---|
| 2 | taildrop | 1.46 | 600 | 1357 / 2261 ms | 12% | 8.2 s | 155 KB | 255 / 0 / 0 |
| 2 | taildrop64 | 1.59 | 242 | 806 / 1075 ms | 7% | 7.0 s | 106 KB | 86 / 0 / 0 |
| 2 | default | 1.60 | 192 | 720 / 1098 ms | 7% | 6.9 s | 112 KB | 0 / 57 / 0 |
| 5 | taildrop | 3.98 | 494 | 629 / 1240 ms | 6% | 6.8 s | 392 KB | 154 / 0 / 0 |
| 5 | taildrop64 | 3.90 | 542 | 597 / 979 ms | 5% | 7.2 s | 211 KB | 238 / 0 / 0 |
| 5 | default | 3.90 | 339 | 613 / 1076 ms | 5% | 7.2 s | 451 KB | 0 / 49 / 0 |
| 20 | taildrop | 15.92 | 1223 | 494 / 744 ms | 4% | 6.7 s | 1238 KB | 182 / 0 / 0 |
| 20 | taildrop64 | 16.35 | 189 | 132 / 156 ms | 0% | 0.15 s | 1 KB | 189 / 0 / 0 |
| 20 | default | 15.64 | 1226 | 492 / 723 ms | 3% | 6.7 s | 1242 KB | 180 / 0 / 0 |
| 100 | taildrop | 76.25 | 1597 | 103 / 133 ms | 0% | 0.11 s | 0 | 1597 / 0 / 0 |
| 100 | taildrop64 | 51.35 | 819 | 101 / 123 ms | 0% | 0.13 s | 0 | 1321 / 0 / 0 |
| 100 | default | 76.61 | 1035 | 136 / 183 ms | 0% | 0.17 s | 6 KB | 1035 / 0 / 0 |

- At 2–20 Mbit/s **the outer TCP's unsent buffer dominates**: 0.1–1.2 MB, 0.4–0.8 s at the rate, under any link queue. Each handshake then waits behind it longer than WireGuard's retry at the lab's timer scale (REKEY_TIMEOUT 0.5 s): every retry is answered too late, and the handshake completes only after the session expires (REJECT_AFTER_TIME, 18 s) and the buffers drain, hence "late" ≈ 7 s for every queue (inferred from the timing: the next handshake came about 19 s after the last instead of 12; not traced). With real timers (5 s retry) that buffer alone wouldn't stop a handshake. The change still halves the inner TCP's retransmits and cuts the median round trip by 0.6 s at 2 Mbit/s; the 20 Mbit/s taildrop64 cell is a run whose outer buffer stayed empty (1 KB), not the queue.
- 100 Mbit/s: tail drops dominate under every queue (256 packets take 30 ms there, CoDel's 100 ms interval hardly starts); a 64-packet queue cost a third of the goodput. The one-run 103 against 136 ms median above was noise: re-run 3 times per policy in review (a65114ed, `TestSendQueueSweep` with THINKPOL_LAB_TP302_RATES=100, POLICIES=taildrop,default): taildrop 119/187/135 ms median (p95 151/204/181), goodput 80.9/82.3/81.2 Mbit/s; this change 134/101/130 ms (p95 181/142/209), goodput 81.1/61.0/76.7; CoDel dropped nothing in any run, so at this rate both run the same tail-drop queue.

With the outer TCP's send buffer capped at 64 KB in device-a's namespace (`THINKPOL_LAB_TP302_WMEM=65536`, 66b9af7d; standing in for TCP_NOTSENT_LOWAT, which caps goodput at about 1.4 Mbit/s here), the link queue's own effect shows (policy names as run then: master = taildrop, fifo64 = taildrop64, cap150ms = the fixed cap with the lane, codel = this change):

| Mbit/s | Queue | Goodput | Retrans | Ping median / p95 | Late | queue_full / expired |
|---|---|---|---|---|---|---|
| 2 | master | 1.32 | 4 | 748 / 1996 ms | 3.4 s | 4 / 0 |
| 2 | fifo64 | 1.32 | 17 | 462 / 593 ms | 0.50 s | 18 / 0 |
| 2 | cap150ms | 1.31 | 47 | 216 / 253 ms | 0.19 s | 0 / 47 |
| 2 | codel | 1.36 | 34 | 148 / 178 ms | 0.16 s | 0 / 36 |
| 5 | master | 1.40 | 157 | 609 / 1897 ms | 1.4 s | 159 / 0 |
| 5 | fifo64 | 1.41 | 24 | 448 / 563 ms | 0.46 s | 25 / 0 |
| 5 | cap150ms | 1.40 | 48 | 185 / 222 ms | 0.15 s | 0 / 54 |
| 5 | codel | 1.51 | 31 | 135 / 182 ms | 0.16 s | 0 / 32 |

Fixed cap against CoDel with today's buffers (5d988f87 and 95eddadb, one run each; cap100ms at 2 Mbit/s: 773 ms median, 247 retrans, at 5: 662 ms, 512): 2 Mbit/s cap150ms 774 and 772 ms against codel 713 and 740; 5 Mbit/s 762 and 771 against 594 and 630, goodput 4.23 and 4.23 against 3.90 and 3.93; 20 Mbit/s 557 against 492; 100 Mbit/s goodput 77.2 and 42.1 against 49.9 and 49.0.

- `path.handshake_queue_full` stayed 0 in every cell: the lane never filled. Handshake drops on master aren't countable (they were plain `queue_full`).

### The lab tests' assertions
`TestSendQueueBelowCappedOuterBuffer` (named TestSendQueueUnderSaturation before review): 2 Mbit/s, the outer buffer capped at 64 KB (without the cap the handshakes fail at the lab's timer scale under any queue, above), 30 s; asserts at least 2 handshakes, each within 300 ms of falling due, and a median round trip under load of at most 400 ms. A check of the link queue alone until TCP_NOTSENT_LOWAT: the product doesn't cap that buffer.

`TestSendQueueUnderSaturation` (added in review): the same upload with the kernel's default buffers, what the product runs; asserts a median round trip under load of at most 1.2 s and at most 400 inner retransmits, halfway between the two queues over 3 runs each (a65114ed): this change 734/781/794 ms, 194/182/184 retransmits, goodput 1.55/1.56/1.56 Mbit/s, CoDel drops 94/81/90; the legacy queue of 256 (`THINKPOL_LAB_TP302_POLICY=taildrop`) 1684/1575/1668 ms, 619/636/609, 1.53/1.52/1.54, queue_full 269/291/262. Handshakes ~6.8 s late with this change, ~8.3 s with the legacy queue (logged, not asserted: the outer TCP held 107–155 KB unsent). `path.wg_control_queue_full` stayed 0.

Before review: On 6c00804a (the head before review): this change 2 handshakes, late 177 ms, median 155 ms, pass; taildrop late 468 ms, median 745 ms, fails both. On 2f5e7c7d: this change 2 handshakes, late 173 ms, median 149 ms, pass (and 158 ms, 156 ms late on 97717af1); `THINKPOL_LAB_TP302_POLICY=taildrop` (the queue as before) late 4.1 s, median 702 ms, fails both (and 729 ms, 495 ms late on 97717af1).

### Merge with TP-300
TP-300 (udp MTU) changes path/link.go too. Whichever merges second keeps this ticket's writer and lanes and reapplies TP-300's too-long log, upCh and linksChanged, then re-runs queue_test.go and TP-300's handover tests. Frames left in an old link's lanes when it is promoted away or closed are lost, as before this ticket; the WireGuard control lane makes that include handshake messages and keepalives (WireGuard retries them).

### Follow-up, not filed
- The outer TCP's unsent buffer is the larger part of the delay under load at 2–20 Mbit/s (0.4–0.8 s, up to 1.2 MB). TCP_NOTSENT_LOWAT, on hold, is the change that reaches it; the 64 KB send-buffer cells above preview its effect (median 135–150 ms with this change).

## Review findings
Round 1 (dc39f121): four reviews, merge after fixes.
- [x] S1 the legacy queue is an explicit option (path.Options.LegacyQueue) set by the composition root, not read from the environment in the library; it never overrides QueueLen; bad values refused
- [x] S2 the lane renamed wgControl (WGControlQueueFull, path.wg_control_queue_full): it carries keepalives too
- [x] S3 per-link CoDel and lane drops on LinkStatus and the local API's Link; QueueFull's comment corrected
- [x] S4 overlay.md and doc.go say the handshake and delay benefit needs a small outer unsent buffer; the goodput cost at 5 Mbit/s; one run per cell; acceptance reworded
- [x] S5 the capped lab cell renamed and documented as a check of the queue alone; an asserting cell on default buffers at 2 Mbit/s the change meets and master fails; iperf3's start polled
- [x] S6 the 100 Mbit/s cells re-run 3 times per policy
- [x] S7 dequeue without dead branches; no off flag in CoDel; the type named codel; one queue construction for addLink and the tests
- [x] S8 CoDel's re-entry branch tested
- [x] N1–N4 nits

## Log
- 2026-12-01 created in backlog
- 2026-12-01 backlog → in-progress — owner: agent-tp302, branch: tp-302-send-queue
- 2026-12-01 built: handshake lane (initiation, response, cookie reply, keepalive) after probes and before packets, 4 in a row at most while packets wait; CoDel on the packet queue; counters path.handshake_queue_full and path.queue_expired; path.queue_full keeps its meaning for packets and probes; lab knob THINKPOL_LAB_PATH_QUEUE=taildrop[n]; iperf3 in the lab image; lab test TestSendQueueUnderSaturation with its sweep
- 2026-12-01 lab sweeps (one run per cell): 95eddadb rates 2,5 and 20,100 with master, fifo64, cap150ms, codel; 5d988f87 rates 2,5,100 with master, cap100ms, cap150ms, codel; 66b9af7d rates 2,5 with the outer send buffer at 64 KB; 2f5e7c7d the final sweep (taildrop, taildrop64, default at 2,5,20,100) and the asserting cell, pass, and with taildrop, fail
- 2026-12-01 mutations, unit (each applied, the tests run, then restored; all killed): no lane (3 lane tests fail); keepalives not in the lane (TestHandshakesGoAheadOfAFullQueue); no burst limit (…FullQueue, TestHandshakeFloodStarvesNeither); handshake lane before control (same two); lane drops counted as queue_full (TestHandshakeLaneIsCappedAndCountedApart); expired drops not counted (both CoDel drop tests); CoDel target 20 ms, interval halved, control law without the square root (TestCoDelDropsAStandingQueue); the last packet droppable (TestCoDelKeepsTheLastPacket); drops not ended under the target (TestCoDelStopsUnderTheTarget); the taildrop knob ignored by the lane, and by CoDel (TestLabTailDropQueue). Lab: the queue as before (THINKPOL_LAB_TP302_POLICY=taildrop) fails both assertions, twice (97717af1, 2f5e7c7d)
- 2026-12-02 the tail-drop knob renamed THINKPOL_PATH_TAILDROP=<n> (was THINKPOL_LAB_PATH_QUEUE=taildrop[n], same code path): any THINKPOL_LAB in package code marks its tests as needing a node (make test's TestNodelessPackagesNeedNoNode failed on c83a59bb); its two mutations re-run, killed
- 2026-12-02 checks on 6c00804a: Mac (cpu-slot) go test ./internal/dataplane/path/... ./internal/agent/localapi/... 0, GOOS=linux go vet ./... 0, make lint 0; lab runner make test 0; lab-gotest TestSendQueueUnderSaturation pass (62 s), and with THINKPOL_LAB_TP302_POLICY=taildrop fails both assertions (exit 2, as intended)
- 2026-12-02 not verified: real WireGuard timers (the lab runs them ÷10, where the outer TCP's unsent buffer alone blocks handshakes at 2–5 Mbit/s); a real device; the udp transport (reality only)
- 2026-12-02 in-progress → review
- 2026-12-02 review → in-progress — round-1 fixes (Review findings)
- 2026-12-02 round 1 (a65114ed, 4dbd9894, 4a5a5a15): S1 path.Options.LegacyQueue set by cmd/thinkpol (up, worker) through agent.WorkerHost.PathLegacyQueue from THINKPOL_LAB_PATH_LEGACY_QUEUE in a lab node only, out of range refused there, with QueueLen or negative refused by path, doc.go "Send queue"; S2 the WireGuard control lane, path.wg_control_queue_full; S3 LinkStatus and the local API's Link carry queue_full, wg_control_queue_full (13), queue_expired (14), QueueFull's comment corrected, buf breaking against master passes; S4 doc.go and overlay.md: the benefit needs a small outer unsent buffer, the default-buffer numbers, the 5 Mbit/s goodput cost, one run per cell where so; acceptance box reworded; S5 TestSendQueueBelowCappedOuterBuffer (the capped cell), TestSendQueueUnderSaturation (default buffers, median ≤ 1.2 s and ≤ 400 retransmits), TestSendQueueSweep, iperf3 waited for with waitListeners; S6 the 100 Mbit/s cells re-run 3 times per policy: no difference (Notes); S7 codel.go: codel, no off flag, dequeue returns the packet (a drop always leaves one), lanes/newLanes shared by addLink and the tests; S8 TestCoDelReentersAtItsLastRate; N1 one enqueue for every lane, wgControlFrame and keepalive in frame.go (writePacket uses keepalive), queuedFrame, the firstAbove-only call commented; N2 tests renamed (TestLegacyQueueIsOneTailDropQueue), slices.Equal, tables, the step goroutine gone (next can't block with a packet queued), CoDel's units commented; N3 next's doc, the Jitter/BatchWindow line (admit, doc.go)
- 2026-12-02 lab runs (a65114ed): TestSendQueueUnderSaturation 3 runs with this change, pass, and 3 with THINKPOL_LAB_TP302_POLICY=taildrop, each failing the 1 s bound it then had (exit 2, as intended); TestSendQueueSweep at 100 Mbit/s, taildrop and default, 3 runs (numbers in Notes)
- 2026-12-02 mutations, round 1 (each applied, the tests run, then restored; all killed): the WireGuard control lane removed, CoDel kept (TestWGControlGoesAheadOfAFullQueue, …LaneIsCappedAndCountedApart, …FloodStarvesNeither, TestLinkStatusCountsItsDrops: unit tests catch it; the lab cells don't isolate it); keepalives not in the lane (…GoesAheadOfAFullQueue); no burst limit (…FloodStarvesNeither, …GoesAheadOfAFullQueue); lane drops counted as queue_full (…LaneIsCappedAndCountedApart, TestLinkStatusCountsItsDrops); expired drops not counted (every CoDel test, TestLinkStatusCountsItsDrops); the last packet droppable (TestCoDelKeepsTheLastPacket and others hang: pop blocks on an empty queue; killed by the test timeout); drops not ended under the target (TestCoDelStopsUnderTheTarget, …ReentersAtItsLastRate); control law without the square root (TestCoDelDropsAStandingQueue); re-entry with count always restarting (delta > 1 → > 100: …ReentersAtItsLastRate/soon); re-entry without the 16-interval limit (…/late); legacy queue still using the lane, still running CoDel, at QueueLen's length (TestLegacyQueueIsOneTailDropQueue each); the legacy option overriding QueueLen, i.e. both accepted (TestLegacyQueueOptionsRefused), and negative accepted (same); per-link counters not surfaced in path (TestLinkStatusCountsItsDrops) and in the local API (TestLinkDropsReachTheStatus); the lab knob read outside a lab node, bad values ignored (TestLabPathLegacyQueue each); the env var read in the library again, os.Getenv of THINKPOL_LAB_PATH_LEGACY_QUEUE in withDefaults (lab.TestNodelessPackagesNeedNoNode). Lab: the uncapped product cell against the legacy queue fails, 3 of 3 (above)
- 2026-12-02 checks on 4a5a5a15 (this commit adds only the ticket): Mac (cpu-slot) go test ./internal/dataplane/path/... ./internal/agent/localapi/... ./cmd/thinkpol/ 0, GOOS=linux go vet ./... 0, make proto-check 0, make lint 0; lab runner make test 0
- 2026-12-02 in-progress → review
- 2026-12-02 review → done (round 1: four reviews, no code defect; fixes made and the delta checked; merged into master)
