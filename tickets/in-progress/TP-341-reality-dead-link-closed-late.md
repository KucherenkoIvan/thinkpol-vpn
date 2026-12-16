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
- [ ] the cause is named in Notes, from evidence (logs, counters or a capture of a late close)
- [ ] `TestLinksUnderTraffic/reality` passes 20 runs in a row, logged
- [ ] a unit test on the fake clock covers the cause and fails without the fix
- [ ] nothing new on the wire; if the fix needs it, the ticket and the design say so
- [ ] `make lint` and `make test` pass

## Notes

## Log
- 2026-12-17 created in backlog (seen in the full labs of TP-315 and TP-320, and on master alone)
- 2026-12-17 backlog → in-progress — owner: agent-tp-341, branch: tp-341-late-close
