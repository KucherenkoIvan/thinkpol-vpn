---
id: TP-349
title: "Tests wait for what happened, not for time to pass"
milestone: M3
area: tests
stream: verification
repo: thinkpol-vpn
size: L
depends_on: []
refs: []
owner: agent-tp-349
branch: tp-349-tests-without-sleeps
---

## Goal
A unit test ends when what it waits for has happened, so the tests are quick and a busy machine doesn't fail them.

## Decisions
- Sleeps and polling loops in tests are banned, with one exception: a check that can't be done better, which says why (owner, 2026-12-22).
- `make lint` refuses them. The lab's tests are [TP-346](TP-346-lab-in-minutes.md)'s.
- No hook in product code only for a test, where a fake clock, a channel or an event the product already has will do.

## Won't handle
- Nothing yet.

## Done when
`make lint` refuses a sleep and a polling loop in a test outside `lab/`. `make test` passes twenty times in a row on a busy machine, and uncached it is quicker than before.

## Notes
- Known to fail without a product reason: `TestLatencyDelaysPacketsAndTheClose`; `TestUnprotectedDNSIsReportedAndRetried` (about 1 in 30 on a busy machine: the second report may come before the next map is taken).
- The path package's tests went over to a fake clock with TP-322: the example to follow.

## Log
- 2026-12-23 created in in-progress, split from TP-346 — owner: agent-tp-349, branch: tp-349-tests-without-sleeps
