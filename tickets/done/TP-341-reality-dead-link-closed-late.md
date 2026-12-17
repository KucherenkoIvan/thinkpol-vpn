---
id: TP-341
title: "A REALITY link that goes dead both ways is closed late"
milestone: M3
area: dataplane/path
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [docs/design/path-liveness.md#busy-links]
owner: "agent-tp-341"
branch: "tp-341-late-close"
---

## Goal
A `reality` link that goes dead both ways under traffic is closed by the dialing end within its bound, 4.5 s after its last answer (docs/design/path-liveness.md), every time. Until the link closes, traffic is stuck on it.

## Context
Seen on master in the lab's `TestLinksUnderTraffic/reality` (lab/liveness_test.go, `deadBothWays`): a blackhole both ways under pings. The dialing end must close its link within 4.5 s of its last answer, plus 1.5 s of slack for the load.

- It closed 12.5 s and 16.5 s after its last answer, and once not within 16.5 s.
- It also passed once, at 2.4 s, so it is intermittent.
- The cause is unknown.

## Scope
- Name the cause from evidence: what the dialing end's path layer and its `reality` link did between the last answer and the close.
- Fix it, in the code or, if the evidence says so, in the test.

## Out of scope
- `TestNotSentLowatKeepsThroughput` and the other flaky tests: TP-307.

## Acceptance
- [x] the cause is named in Notes, from evidence (logs, counters or a capture of a late close)
- [x] `TestLinksUnderTraffic/reality` passes 20 runs in a row, logged
- [x] a unit test on the fake clock covers the cause and fails without the fix
- [x] nothing new on the wire; if the fix needs it, the ticket and the design say so
- [x] `make lint` and `make test` pass

## Notes
**Cause.** The busy rules learn of a frame only once its write returns, and a link turns suspect only on a frame written S or more after its last answer. Behind a blackhole a `reality` stream takes frames until its unsent bound is full (16 KiB at the floor, records of at least 512 bytes: 0.9–1.7 s of 20 ms pings). Then the writer is held in one write for good. If that happens before S (0.5–1.5 s, drawn) is over, no later frame is ever written, no deadline is set, and only the idle probe, 8–24 s after the last answer, finds the link dead. Until then everything sent to it waits behind the held write: what the user sees is the tunnel stuck for 9–26 s instead of 2–4.5 s.

**Evidence** (the close line's new `burst_spacing`, `suspect_for`, `write_blocked`; 13 runs without the fix, device-a, cut both ways; times after its last answer):

| run | writer held at | S | suspect at | closed at |
|---|---|---|---|---|
| late | 1.00 s | 1.21 s | 14.66 s, the idle wait | 15.96 s |
| late | 0.89 s | 1.47 s | not within 17.3 s | not within the test's 16.5 s |
| 11 in time | 0.95 to 1.59 s | 0.50 to 1.29 s, each below its run's held time | 0.76 to 1.64 s | 2.06 to 3.03 s |

**Hypotheses ruled out, by the same lines.** An answer read late: `last_in` equals `last_answer`, and nothing new came after the cut. The suspect state reset by a non-answer: it was never entered before the idle wait. Queue or unsent bound delaying the probe: the close comes T (1.3 s) after suspect in both kinds of run, whether the probe leaves or not. Old and new link confused, or the test's clock: the line is the node's own, of the link dialed before the cut (its local port, age 49 s). The unsent bound does play a part: it is what makes the send buffer fill within S.

**Fix.** A write still in progress counts as a frame written: begun within S of the last answer (P), it makes the link suspect at P + S + R; begun later, when a frame written then would. So the link is suspect within S + R as designed (`heldLocked`, derived from the write's begin, the clock, S and R; nothing is stored for it). Nothing new on the wire: same frames, S still drawn per answer. A held frame that expects no answer (a reply, a keepalive) can draw a probe that it wouldn't have drawn once written.

**How much changes.** More than the rare late close. Under bulk traffic the writer is held almost at once, so before, nearly every total stall on `reality` was ridden out for 9 to 26 s. Now a stall longer than S + R + T (2.0 to 4.5 s) closes and redials the link, as the approved design always said. What comes with it: the link's siblings are probed at T/2, traffic can fail over, and a close within 30 s of a return to an earlier endpoint is a strike, which delays the next return. A stall that ends sooner closes nothing.

**For TP-304.** It changes the same writer. The invariant (path's doc, "Busy"): `writing` is set before every transport call that can block, flushes included, and cleared when that call returns, however many frames it finished. `beginWriteLocked` and `endWriteLocked` do that and nothing else; `stampLocked` only stamps. A batch takes one begin before its transport call and one end after it, a flush likewise. A refused frame rolls `latest` back for itself alone: it is the newest stamped, and the frames held before it are still written, so they keep their seqs (corrected by TP-304's review).

## Log
- 2026-12-17 created in backlog (seen in the full labs of TP-315 and TP-320, and on master alone)
- 2026-12-17 backlog → in-progress — owner: agent-tp-341, branch: tp-341-late-close
- 2026-12-17 reproduced: 13 lab runs of TestLinksUnderTraffic/reality without the fix, the close line's diagnostics added first (e1f78ee6, da9caa8b): 2 late, 11 in time, machine load 3 to 27; the writer was held before S was over in both late ones and in no other
- 2026-12-17 fixed (00fced84): a write in progress counts as a frame written; path's doc and path-liveness.md ("Held writer") updated. Code unchanged since
- 2026-12-17 lab at 00fced84: TestLinksUnderTraffic/reality 20 runs in a row passed, load 2 to 18, another lab beside most of them. Cut both ways, device-a closed its link this long after its last answer: 2.93 3.26 2.06 3.23 2.40 2.17 3.10 3.64 and, over the other twelve, 2.31 to 3.72 s; cut from server-1 under a one-way stream, 2.07 to 3.02 s. In 6 of the 40 cuts the writer was held before S was over, the case that was late: closed after 2.67 to 3.72 s
- 2026-12-17 lab at ae6a5cae: TestLinksUnderTraffic (udp 84 s, reality 120 s), TestIdleLinksProbeAtRandom (udp 296 s, reality 360 s) and TestASaturatedCleanUplinkDoesNotRedial (427 s: a saturated upload, whose writer waits on the unsent bound; no loss-driven redial tried, and its log does not say whether liveness closed a link) passed. No full lab run
- 2026-12-17 mutations, each applied, path's tests run, restored; all killed: no held deadline from an answer, none from a late write, the rule off, a held time due without R (TestALinkWhoseWriterIsHeldClosesWithinTheBusyBound); suspect with no write in progress (that test, TestASparseSenderFindsADeadLinkAfterItsNextFrame, TestAReceiveOnlyEndClosesOnTheNoticeOrByTheIdleRule); an answer not moving the deadline (TestAHeldWriterThatIsAnsweredSendsNoProbes)
- 2026-12-17 at ae6a5cae: go test ./... on a Mac, make test on Linux, make lint, go vet for linux and windows: all exit 0
- 2026-12-17 found, out of scope: TestARefusedUnsentBoundIsCountedOnceAndLogged is flaky on master too (4 of 60 000 runs there, 12 of 60 000 here): its two nodes log to one bytes.Buffer without a lock, and a "link up" line can overwrite the refusal's. For TP-307
- 2026-12-17 in-progress → review
- 2026-12-17 review → in-progress — review round 1 (J1 to J6): the begin and end of a write split from stamping, the held deadline derived, tests of a writer freed in time, the size of the change said
- 2026-12-17 review round 1, code (64f3b66e): `beginWriteLocked`/`endWriteLocked` split from `stampLocked`, around frames without seq and ack too, so a V1 packet or probe held in its write now counts where it didn't (nothing changes while the link keeps the V1 rule); the held deadline derived (`heldLocked`), the link's timer only ever moved earlier, so no frame resets it; `suspectSince` for `probing` and its time; `close` reads the clock once. Decision: no deadline of a frame with seq and ack changed, checked by a throwaway build that kept the old stored deadline beside the derived one and panicked on a difference (path's whole test suite, no difference, and a check that the comparison ran)
- 2026-12-17 new tests: a writer freed before S + R + T keeps the link up (TestALinkWhoseWriterIsFreedInTimeStaysUp); a held keepalive, a held V1 packet with no room, `write_blocked` in the close line (TestALinkWhoseWriterIsHeldClosesWithinTheBusyBound); a write held since before the far end read acks (TestAWriteHeldSinceBeforeTheSwitchCounts). With -race, 200 runs: exit 0
- 2026-12-17 mutations on the final code, each applied, path's tests run, restored; all 17 killed. The rule: no held deadline from an answer, none from a late write, the rule off, due without R, suspect with no write in progress, the end of a write not noted, an answer not moving the clock, an answer keeping the suspect state while a write is held, the timer not armed at a write's begin, the timer never moved earlier. What counts: a keepalive's write not, a V1 control frame's not, a V1 link's packet not, a V1 packet that fills its buffer not, one refused longer not. The log: `write_blocked` missing, `write_blocked` from the wrong time
- 2026-12-17 at 1e4f79ae: go test ./... on a Mac, make test on Linux, make lint, go vet for linux and windows: all exit 0
- 2026-12-17 lab at 1e4f79ae: TestLinksUnderTraffic/reality 20 runs in a row passed (about 70 s each, other labs beside them). Cut both ways, device-a closed its link this long after its last answer: 3.19 2.93 2.15 2.48 2.43 2.91 2.93 3.00 2.59 3.14 2.64 3.16 2.10 2.50 2.48 2.25 2.87 2.32 2.53 3.05 s; cut from server-1 under a one-way stream, 2.03 to 2.94 s. Its 1 s blackout was ridden out at the first try in all 20. TestASaturatedCleanUplinkDoesNotRedial, which now fails if either end closes a link, passed 3 of 3 (405, 398 and 395 s). No full lab run
- 2026-12-17 in-progress → review
- 2026-12-17 review → done — merged into master on the owner's go, after TP-310, whose changes to path-liveness.md (option names) and lab/sendqueue_test.go (`upCommand`, the config.json comment) are kept beside this ticket's. Every box is ticked. Open: no full lab has run with the fix; one of everything merged comes with TP-304, whose batching must keep the invariant in Notes ("For TP-304")
