---
id: TP-412
title: "A site's reset reaches the client as a reset only"
milestone: M4
area: reality
stream: transports
repo: thinkpol-vpn
size: S
depends_on: []
refs: [RR31]
owner: orchestrator
branch: tp-412-reset-before-fin
---

## Goal
A stranger spliced to the site gets what the site sends. When the site resets the connection just as the stranger writes, the stranger now and then got a FIN before the reset, which the site itself never sends. `TestATargetResetBeforeAJoinedSpliceResetsTheClient` fails for that in about 3 of 100 runs.

## Decisions
- A socket reports a reset once: to the read or to the write, whichever asks first. The read waits for a write that may be taking it, so it no longer takes the end that is left for a FIN.

## Won't handle
- Connections without a descriptor: only tests have them.

## Done when
The test passes every time, and the splice is no slower.

## Log
- 2026-12-28 created: TP-038's author saw the test fail
- 2026-12-28 built. The test, 240 times on two cores: 9 failures before, none after. Reviewed by go-paranoid and Grok: nothing found. A write without a deadline still tells the read late; only a test has one
- 2026-12-28 in-progress → done — 0 of 2000 repeats failed; merged into `master` with TP-411, whose full lab ran on both
