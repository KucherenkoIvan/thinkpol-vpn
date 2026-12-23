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
- A polling loop the linter can't name: it refuses `time.Sleep`, `time.Tick` and helpers called `eventually`, `waitFor` or `waitUntil`, not a loop over a ticker or `time.After`. That needs an analyzer of our own; review catches it until then.
- Memory of a big `-count` or a `-race` run: three packages' tests run with the garbage collector off, so one process grows with every repeat. `make test` runs each once.

## Done when
`make lint` refuses a sleep and a polling loop in a test outside `lab/`. `make test` passes twenty times in a row on a busy machine, and uncached it is quicker than before.

## Notes
- Known to fail without a product reason: `TestLatencyDelaysPacketsAndTheClose`; `TestUnprotectedDNSIsReportedAndRetried` (about 1 in 30 on a busy machine: the second report may come before the next map is taken).
- The path package's tests went over to a fake clock with TP-322: the example to follow.

## Log
- 2026-12-23 created in in-progress, split from TP-346 — owner: agent-tp-349, branch: tp-349-tests-without-sleeps
- 2026-12-23 sleeps in tests outside `lab/` went from 176 to 17, each with its reason at the line; uncached `make test` on the same busy machine from 174 s to 81 s
- 2026-12-23 fixed on the way: the in-memory transport's close could drop a packet the reader had just taken (`TestLatencyDelaysPacketsAndTheClose`)
- 2026-12-23 reviewed once (go-paranoid, Grok), findings answered
- 2026-12-23 in-progress → review — not verified: twenty whole runs in a row. The longest streak was seven; the flakes found then are fixed, and the changed tests passed ten times each, but the whole suite wasn't repeated after that. "Refuses a polling loop" holds only for the helper names above
- 2026-12-23 review → done — merged; twenty uncached runs of the whole suite passed in a row on a busy Linux machine, two at a time (two earlier ones, started at the same second, failed on each other in `lab/devicetest`, whose launch test looks for leftovers in the shared /tmp)
