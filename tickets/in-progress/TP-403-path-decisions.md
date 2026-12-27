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
