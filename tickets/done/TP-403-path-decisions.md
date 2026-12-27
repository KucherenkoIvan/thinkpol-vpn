---
id: TP-403
title: "Choosing a link and calling it dead are plain functions"
milestone: M5
area: path
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-374]
refs: [docs/design/path-liveness.md#busy-links, docs/design/overlay.md#data-plane-every-node-one-binary]
owner: "agent-path"
branch: "tp-403-path-decisions"
---

## Goal
The rules that decide when a link is dead, which endpoint is dialed next and which way a packet takes stand in one place, apart from the code that opens connections, sets timers and moves packets. Today `liveness.go` and `dial.go` decide in methods of a running link and of its dial loop, so a rule can only be tested through both.

## Decisions
- The owner, 2026-12-27: yes to this step of the clean-up. It touches no file of the agent, so it runs beside those steps.
- A package under `internal/dataplane/path` holds the decisions: state, inputs (the time, random bytes, what was just seen), and what to do as the result. It imports nothing that runs, dials, logs or locks; lint holds that.
- In it: **a link's liveness** (the clock, the deadlines, suspect, dead, the measured round trip); **the endpoints** (the next one, how long one that failed rests, back to a preferred one, how often a degraded link is replaced); **the first hop** (`selectHop`, which is one already, and the choice of the fastest).
- The link, the dial loop and the node keep the locks, the timers and the sending, and do what comes back.
- Not one value or rule changes: those of path-liveness.md are the owner's.
- No aggregates, events or use cases: this is the packet path.

## Won't handle
- Queues, pacing and batching: they are the packet path itself.

## Done when
The decisions have tests without a link, a timer or a goroutine, and tests that only reached them through a whole node go. The other tests of the package pass unchanged. A packet costs as much as before. Moving the rules adds next to no lines, tests included.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress — owner: agent-path, branch: tp-403-path-decisions
- 2026-12-27 the rules stand in `internal/dataplane/path/decide`. Two things differ from before, neither in what a packet does: a link reads its transport's wakeup limit and dial timeout once, when it is made; and a measurement that ends with no hop working no longer logs a faster hop without a name and forgets the fastest one (one line)
- 2026-12-27 old and new rules gave the same results over 120,000 random runs and 2,000,000 hop choices; a frame costs 127.9–129.2 ns, before 127.0–133.2, with the same one allocation
- 2026-12-27 "next to no lines" isn't fully met: about 75 more lines of product code without comments, for the state's types and the calls between the two packages
- 2026-12-27 `TestBothEndsLeaveARelayAtOnce` failed in about one race run of nine on `master` too: it drained in the instant it sent, so a packet that came early left the next step empty and counted as lost. It waits for the packets now; the longest loss is 3.4 s
- 2026-12-27 reviewed by go-paranoid and Grok: no change of behaviour found; a race in a new test, two reads of the clock where one was, the lint rule that let `decide` read the clock, and doubled tests are fixed
- 2026-12-27 the lab's `TestAMemberPicksTheExitAndTheTransports` failed once: when the notice that closes a link is lost, the server goes on for up to 4 s and the device's kernel answers its closed port by ICMP, on `master` too. The test counted that as a packet of the device's; it leaves ICMP out now
- 2026-12-27 Go 1.26.12, which go.mod names, crashes in its runtime in this package's race tests on two cores or more, `master`'s code too; 1.27.4 doesn't, nor does 1.26.12 on one core. The race runs here are on one core
- 2026-12-27 in-progress → review — on the final code: `make lint`, `make test`, the race tests of `path`, the full lab
- 2026-12-27 review → done — merged
