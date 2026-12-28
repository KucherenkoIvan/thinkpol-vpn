---
id: TP-422
title: "A full lab in under five minutes"
milestone: M4
area: tests
stream: verification
repo: thinkpol-vpn
size: M
depends_on: [TP-359]
refs: [docs/design/lab.md#censor-lab]
owner: agent-lab-speed
branch: tp-422-lab-speed
---

## Goal
`make lab-test` takes under five minutes on a machine with twelve cores, and finds what it finds today. It took four minutes at v0.4.0 and takes eight to twelve now, and every ticket that touches the VPN waits for one.

## Decisions
- The owner wants two to five minutes and no queue (2026-12-13, 2026-12-28).
- Measured 2026-12-28: the tests of `lab/` add up to 6,150 s, run twelve at a time, and end after 570 to 650 s. Most of that is waiting for real timers, not work.
- The three minutes after which a quiet link closes run faster in the lab's build of thinkpol, as WireGuard's timers do. The product gets no setting for it.
- More labs run at once where they only wait.
- A test that shows nothing another one shows goes, or joins it. What protects against leaks stays.

## Won't handle
- The tests that judge speed (`make lab-perf`).

## Done when
Three full labs in a row pass in under five minutes each on a machine with twelve cores and nothing else running, and each test that went is named in the log with the test that covers it.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-lab-speed, branch: tp-422-lab-speed
