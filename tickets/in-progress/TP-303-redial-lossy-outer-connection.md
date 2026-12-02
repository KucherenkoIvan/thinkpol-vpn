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
- [x] a lab test where one outer connection gets per-flow loss (netem/tc on that 5-tuple only), and the link moves to a clean connection within a time stated in the design
- [x] no flapping under uniform loss: with the same loss on every flow, the link redials at most the cap's number of times and then stays
- [x] counters for redials (tried, moved, kept) and one log line per redial with the two connections' resent shares
- [x] the design written, with the threshold, window, backoff and cap and their reasons
- [x] the loss rule and the connect timeout are configurable from the node file, `up`'s flags and `THINKPOL_*`: `redial_on_loss`, `redial_loss_threshold`, `redial_min_wait`, `redial_max_per_hour`, `connect_timeout`, out-of-range values exiting 78

## Context
Measured on 2026-12-01 on a real mesh, a device on a home network and a relay on a remote VPS. On one network path to the relay, some outer connections lost 5–10% of their packets for their whole life (cwnd 9–17, 12–15 RTOs, 5–6% of bytes resent, about 1 Mbit/s), while a fresh connection minutes later was clean (cwnd 48 → 200, 4 KB resent in 9 MB, 16–34 Mbit/s). Plain TCP and ICMP to the same host showed the same per-connection fate, so the loss belongs to the path, per 5-tuple, not to thinkpol. One bad connection stayed bad for 1 h 22 min.

## Notes
- Depends on make-before-break link replacement: TP-300 built it for a link's return to its preferred endpoint (internal/dataplane/path/prefer.go).
- Built after a sweep confirms the pattern (per-5-tuple loss that a fresh connection escapes).
- Built (2026-12-02): internal/dataplane/path/redial.go (the rule), prefer.go hold (runs it in the dial loop beside prefer), transport/resends*.go (TCP_INFO on Linux, TCP_CONNECTION_INFO on macOS, none elsewhere), reality's dialer (2 s per TCP connect attempt, then a fresh socket) and listener (a credential keeps its two newest links; a third supersedes the oldest), memory's stream network likewise. Design: docs/design/path-liveness.md "Loss"; RR73; path's doc "Loss".
- Rule (fix round 1): 512 KiB windows sampled every 2 s while the link sends data (probes don't count); two in a row resending 4 % or more → dial a fresh connection to the same endpoint, prove it 3 s, hand the traffic over to it through TP-300's handOver with a judge: its first window skipped (slow start), the mean of the next two must be under 4 % and at most half the baseline (the mean of the two trigger windows), the trial capped at 2 min (unjudged: the candidate keeps the traffic, the try counts no better). The loser stays open, reading, until the far end's packets come on the winner and stop on the loser for twice the RTT (50 ms at least) and its queues drained, or 30 s. Only a judged-better candidate clears the doubling; a try whose old link closed first counts nothing. Waits 2 min after a try (`redial_min_wait`), doubled per no-better try in a row, 1 h after three; ±25 %; at most 4 tries an hour (`redial_max_per_hour`); `redial_on_loss` false only measures. A server retires a second accepted link of a transport that outlives a try (3.5 min) unless it sends on it. A try stops TP-300's background dials, which restart after it.
- The dial path before this: one connect under the whole 6 s DialTimeout, so a blackholed SYN cost the full 6 s (the kernel's retries reuse the 5-tuple), then the dial loop's backoff.
- Lab, fix round 1 (heads ee1eba32 and aef984e4, which differ in lab tests only): per-connection 6 % loss moved in 22.9 s and 27.1 s (bound 40 s), longest ping gap 223–225 ms (bound 1 s); one lossy connection under a saturating upload at 2 Mbit/s on a fresh connection in 43.4 s, judged cleaner (bound 60 s); uniform 6 %: 3 tries by 94 s and 136 s, all kept, none in the next 110 s; a saturated clean uplink, 10 min at 1 and at 2 Mbit/s, three runs: 0 tries, resent 0.40–1.60 % and 0–0.45 %; the node file with redials off: judged lossy at 6.3 % in 6.7 s, no try in a minute.
- `udp` links aren't judged: nothing is retransmitted under them, liveness covers them. Windows isn't read (SIO_TCP_INFO not wired). Only the dialer judges: loss that only the server's sending sees isn't (RR73).
- Lab (heads 0740376e and a0fe3327, one run each): per-connection 6 % netem loss moved in 13.1 s and 13.2 s (two runs; bound 40 s), second connection 6.2 s after the loss, longest ping gap across the move 26 ms and 226 ms (bound 1 s), 1 try, moved. Uniform 6 % loss: 3 tries in 50.2 s and 52.1 s, all kept, none in the next 60 s, link up throughout, judged at 5.1–6.6 %. TP-302 send-queue lab at 1/2/5 Mbit/s (head 39839190): a saturating upload alone resent 1.62 % / 0.60–1.66 % / 0 %, no try.

## Log
- 2026-12-01 created in backlog (owner: measurement follow-up)
- 2026-12-02 depends_on: [TP-300], whose return to the preferred endpoint brought make-before-break link replacement; Notes updated
- 2026-12-02 backlog → in-progress — owner: agent-transport, branch: tp-303-redial-lossy
- 2026-12-02 checks on 44b5bfc5: Mac go test of path/..., transport/..., agent, agent/localapi, cmd/thinkpol exit 0; make lint exit 0; GOOS=linux go vet ./... exit 0; make proto-check exit 0 (buf breaking against master); make test on Linux exit 0
- 2026-12-02 lab-gotest ./lab on a0fe3327, exit 0: TestALossyConnectionMovesToACleanOne, TestUniformLossDoesNotChurn, and the regressions TestALinkReturnsToRealityAfterFallingBackToUDP (back 5.4 s, gap 209 ms), TestSendQueueBelowCappedOuterBuffer, TestSendQueueUnderSaturation; the TP-302 sweep at 1/2/5 Mbit/s on 39839190, exit 0, no redial
- 2026-12-02 mutations, killed: one lossy window triggers (TestARedialNeedsTwoLossyWindowsInARow); threshold exclusive (same); no hour's wait after three (TestRedialsBackOffAndStopOnUniformLoss, TestUniformLossStopsTheRedialsAfterThreeTries); no doubling, no jitter (TestRedialsBackOffAndStopOnUniformLoss); no hourly cap (TestRedialsPerHourAreCapped); window age ignored (TestLossMeterJudgesWindowsOfBytesSent); judged before a full window (same, TestOnlyALinkThatSendsIsJudged); any improvement counts as better, candidate's counters not read (TestALossyLinkKeepsItsConnectionWhenTheFreshOneIsNoBetter); old link closed before the move (TestALossyLinkMovesToACleanerConnection); redial counts not in status (same)
- 2026-12-02 mutations, killed: memory stream supersedes at once (TestConformance/stream/Redial); reality keeps one link per credential (reality TestConformance/Redial); connect gives up after one blackholed attempt, connect retries a refusal (TestConnectRetriesABlackholedSYNOnAFreshSocket); darwin counters swapped (TestTCPResendsCountWhatWasSent); status drops the share or the counts (TestRedialsAndResentShareReachStatusAndCLI); lab knob outside the lab (TestLabLossRedialGap); device gap above the default (TestDeviceHostLossRedialGap); lab: threshold 50 % (TestALossyConnectionMovesToACleanOne, no move in 60 s), no hour's wait (TestUniformLossDoesNotChurn, a 4th try)
- 2026-12-02 mutation survived: hand-back promote skipped on a kept try (redial.go): the in-memory transport closes the retiring candidate within a millisecond, before the test's 2 ms poll sees the active link; on reality it saves the leader's packets of one round trip, so it stays
- 2026-12-02 not verified: macOS counters on a real lossy path (unit test on loopback only; whether tcpi_txbytes includes retransmits is assumed), a device run; Windows reads none (SIO_TCP_INFO not wired)
- 2026-12-02 in-progress → review
- 2026-12-02 review → in-progress — fix round 1 (B1–B3, S1–S7, N1–N2)
- 2026-12-02 fix round 1 built: B1 three outcomes (redial.go tryOutcome, redials.done); B2 threshold 4 %, first candidate window skipped, judged on the mean of two against the trigger windows' mean, trial capped at 2 min (redial.go judge, lossTrial); B3 one hand-over machine (prefer.go handOver with an optional judge, settle); S1 node keys redial_on_loss, redial_loss_threshold, redial_min_wait, redial_max_per_hour, connect_timeout (agent Config, NodeSettings, WorkerConfig, TransportOptions, reality.Options.ConnectTimeout); S2 shadow links retired (redial.go retireShadows, node.go watch); S3 ResendReader needs KeepsTwo (transport/resends.go, transporttest), memory's ordered slice and Latency; S4 a try stops prefer (prefer.go hold); S5 dataOut gate (link.go); S6 docs; S7 names; N1 nits; the lab knob THINKPOL_LAB_LOSS_REDIAL_GAP removed for the real key
- 2026-12-02 mutations, killed: unjudged trial ends as better (TestUnjudgedCandidatesStillStopTheTriesAfterThree); candidate judged on its first window, half-baseline rule dropped (TestAJudgeSkipsTheFirstWindowAndKeepsOnlyAClearlyCleanerCandidate); baseline from the last trigger window (TestTheBaselineIsTheMeanOfTheLossyRun); loser retired at once on a hand-back, and the hand-back promote skipped, under 5 ms injected latency (TestNoPacketIsLostAcrossATry); shadow retirement removed, shadow rule keeping the newest over the active (TestAShadowLinkIsRetired); sampling gate on packetsOut (TestOnlyALinkThatSendsIsJudged); prefer left running during a try (TestATryAndAReturnTakeTurns); a not-a-try counted (TestRedialsBackOffAndStopOnUniformLoss, TestRedialsPerHourAreCapped); redials off ignored (TestARedialNeedsTwoLossyWindowsInARow); operator off, threshold, min wait, per hour each ignored in path (TestTheOperatorsLossSettingsApply, TestRedialsOffStillMeasure)
- 2026-12-02 mutations, killed: each node-file key ignored, 5 (TestNodeSettingsPrecedence); Config.LossRedial dropping off, threshold, min wait, per hour, 4 (same); connect timeout dropped by the device, the worker, agent.Transports, reality's dialer, reality's option (TestTransportsMarkSocketsPerMode, TestTransportsTakeTheConnectTimeout, TestADialsConnectsAreBoundByTheConnectTimeout); the loss rule dropped from the server's worker config, the worker's data plane, the engine config, the wire encoding (TestTheWorkerConfigCarriesTheLinksSettings, TestWorkerConfigRoundTrip); reality's harness without KeepsTwo, a ResendReader (TestConformance/Redial, TestConformanceLateTable/Redial); memory's latency ignored (TestLatencyDelaysPacketsAndTheClose)
- 2026-12-02 mutations, survived: the old link retired at once after a judged move (equivalent: the far end moved during the trial); settle's "far end seen on the winner" or "no data on the loser for 2×RTT" removed alone (each backs the other; both removed is the retire-at-once mutant, killed); settle's drained-queues guard (uncovered: no test leaves data queued on the loser when it retires; kept because a close notice, on the control lane, would pass that data)
- 2026-12-02 lab tests aren't mutated in code (no mutated branch is pushed); in development runs TestALossyConnectionUnderASaturatingUploadMoves failed when the lossy link closed during the trial (judged then by moved alone; now by outcome) and TestTheNodeFileSetsTheLossRule when liveness replaced the lossy link (now allowed: no try)
- 2026-12-02 checks on a33498fb: Mac go test of path/..., transport/..., agent, agent/localapi, cmd/thinkpol exit 0; make lint exit 0; GOOS=linux go vet ./... exit 0; make proto-check exit 0; Linux make test exit 0, make lint exit 0
- 2026-12-02 lab-gotest ./lab on ee1eba32, exit 0: TestALossyConnectionMovesToACleanOne, TestALossyConnectionUnderASaturatingUploadMoves, TestUniformLossDoesNotChurn, and the regressions TestALinkReturnsToRealityAfterFallingBackToUDP (back 4.6 s, gap 211 ms), TestSendQueueBelowCappedOuterBuffer, TestSendQueueUnderSaturation; TestASaturatedCleanUplinkDoesNotRedial at 10 min a rate: two runs on ee1eba32 exit 0 (a third cut by the harness's 1 h timeout mid-cell, no try before), one on aef984e4 exit 0; TestTheNodeFileSetsTheLossRule on aef984e4 exit 0; ee1eba32..a33498fb changes lab tests, docs and this ticket only
- 2026-12-02 in-progress → review (fix round 1)
- 2026-12-02 review → in-progress — fix round 2 (R1–R6)
