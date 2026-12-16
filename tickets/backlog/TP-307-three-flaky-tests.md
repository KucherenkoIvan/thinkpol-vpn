---
id: TP-307
title: "Four flaky tests on master"
milestone: M3
area: dataplane/path
stream: verification
repo: thinkpol-vpn
size: S
depends_on: []
refs: [docs/design/path-liveness.md#busy-links]
owner: ""
branch: ""
---

## Goal
Four tests that fail now and then on master pass every time, because they run on a fake clock and count only what they mean to bound.

## Context
- internal/dataplane/path TestALinkWhoseOldConnectionKeepsClosingMidTrialDoesntChurn (redial_test.go) fails about 3 of 30 runs. It runs on wall-clock time under t.Parallel. It also counts every dial, while the hour cap counts only loss tries, so a liveness close under its 5 % loss redials outside the cap.
- internal/dataplane/path TestAReattachedFarEndIsAckedAfresh (liveness_test.go) fails about 3 of 40 runs ("2 probes under two-way traffic after A re-attached").
- internal/dataplane/transport/memory TestLatencyDelaysPacketsAndTheClose (memory_test.go) failed in full test runs during TP-305 ("use of closed network connection" for the second packet) and passed alone.
- internal/dataplane/path TestATryOnALinkOlderThanTheShadowBoundIsJudged (redial_test.go) failed once in a full `make test` run on 2026-12-02 (1 of 436 packets lost) and passed on rerun.
- lab TestNotSentLowatKeepsThroughput (lab/notsent_test.go) fails alone on master, not only under load: its unsent bound settles at 55–134 KiB, and the test wants 128–640 KiB. So it may be a wrong expectation or a real defect.
- lab/agentlock_test.go has a marker race: the test adds and deletes its marker rule once, so a monitor that isn't listening yet never shows it. TP-301 fixed the same race in its own test (lab/routechurn_test.go), which repeats the marker until the monitor shows it.

## Scope
- Move the four tests onto the fake clock (testing/synctest).
- Count only what each test means to bound: the churn test counts loss redials against the cap, not every dial.
- Fix the code instead if a test shows a real race.

## Out of scope
- Other slow or real-time tests.

## Acceptance
- [ ] each of the four tests (TestALinkWhoseOldConnectionKeepsClosingMidTrialDoesntChurn, TestAReattachedFarEndIsAckedAfresh, TestLatencyDelaysPacketsAndTheClose, TestATryOnALinkOlderThanTheShadowBoundIsJudged) passes 200 runs (`-count 200`) with no failure, logged
- [ ] each still fails when the behaviour it guards is broken, the mutations listed in the Log
- [ ] `make lint` and `make test` pass

## Notes

## Log
- 2026-12-02 created in backlog (from TP-305's review)
- 2026-12-02 added a fourth flaky test, TestATryOnALinkOlderThanTheShadowBoundIsJudged (from TP-299's merge)
- 2026-12-17 Context: TestNotSentLowatKeepsThroughput fails alone on master, and lab/agentlock_test.go has the marker race TP-301 fixed in its own test
