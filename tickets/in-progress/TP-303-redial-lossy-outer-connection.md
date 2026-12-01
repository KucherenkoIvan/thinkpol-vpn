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

## Context
Measured on 2026-12-01 on a real mesh, a device on a home network and a relay on a remote VPS. On one network path to the relay, some outer connections lost 5–10% of their packets for their whole life (cwnd 9–17, 12–15 RTOs, 5–6% of bytes resent, about 1 Mbit/s), while a fresh connection minutes later was clean (cwnd 48 → 200, 4 KB resent in 9 MB, 16–34 Mbit/s). Plain TCP and ICMP to the same host showed the same per-connection fate, so the loss belongs to the path, per 5-tuple, not to thinkpol. One bad connection stayed bad for 1 h 22 min.

## Notes
- Depends on make-before-break link replacement: TP-300 built it for a link's return to its preferred endpoint (internal/dataplane/path/prefer.go).
- Built after a sweep confirms the pattern (per-5-tuple loss that a fresh connection escapes).
- Built (2026-12-02): internal/dataplane/path/redial.go (the rule), prefer.go hold (runs it in the dial loop beside prefer), transport/resends*.go (TCP_INFO on Linux, TCP_CONNECTION_INFO on macOS, none elsewhere), reality's dialer (2 s per TCP connect attempt, then a fresh socket) and listener (a credential keeps its two newest links; a third supersedes the oldest), memory's stream network likewise. Design: docs/design/path-liveness.md "Loss"; RR73; path's doc "Loss".
- Rule: 512 KiB windows sampled every 2 s while the link sends; two in a row resending 2 % or more → dial a fresh connection to the same endpoint, prove it 3 s, move the traffic to it make before break, judge its first window within 30 s; it stays if under 2 % and at most half the old share (or too little traffic to judge, or the old one closed), else the old one takes the traffic back. Waits 2 min after a try, doubled per no-better try in a row, 1 h after three; ±25 %; at most 4 tries an hour.
- The dial path before this: one connect under the whole 6 s DialTimeout, so a blackholed SYN cost the full 6 s (the kernel's retries reuse the 5-tuple), then the dial loop's backoff.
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
