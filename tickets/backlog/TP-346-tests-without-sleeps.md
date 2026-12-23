---
id: TP-346
title: "Tests without sleeps, and a full lab run in minutes"
milestone: M3
area: lab
stream: verification
repo: thinkpol-vpn
size: L
depends_on: []
refs: []
owner: ""
branch: ""
---

## Goal
Tests wait for what happened, not for time to pass. Connection tests run on a bad network by default. A full lab run gives an answer in minutes.

## Decisions
- Sleeps and polling loops in tests are banned, with one exception: a check that can't be done better (owner, 2026-12-22).
- A full lab run stays under 15 minutes; 2 to 5 is the wish.

## Won't handle
- Nothing yet.

## Done when
`make lint` refuses a sleep in a test. A full lab run on `master` passes three times in a row within the budget. Lab connection tests have delay, loss and a rate limit unless they say why not.

## Notes
- The path package's own tests belong to TP-322.
- Known to fail without a product reason: `TestLatencyDelaysPacketsAndTheClose`, `TestUnprotectedDNSIsReportedAndRetried` (about 1 in 30 on a busy machine: the second report may come before the next map is taken), the marker race in lab/agentlock_test.go.
- Missing: a test that links stay up under steady traffic at production timings.
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-307-three-flaky-tests.md`, `git show 6005a763:tickets/backlog/TP-214-agent-test-links-stay-up-under-steady-traffic.md`, `git show 6005a763:tickets/backlog/TP-162-lab-link-impairment-and-added-delay-under-load.md`, `git show 6005a763:tickets/backlog/TP-173-tests-without-fixed-sleeps.md`, `git show 6005a763:tickets/backlog/TP-268-lab-critical-path-longest-tests-first.md`. Where they differ, this ticket wins.

## Log
- 2026-12-22 created in backlog; absorbs TP-307, TP-214, TP-162, TP-173, TP-268
