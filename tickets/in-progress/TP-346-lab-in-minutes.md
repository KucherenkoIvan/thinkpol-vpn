---
id: TP-346
title: "A full lab run in minutes"
milestone: M3
area: lab
stream: verification
repo: thinkpol-vpn
size: L
depends_on: []
refs: []
owner: agent-tp-346
branch: tp-346-lab-in-minutes
---

## Goal
A full lab run gives an answer in minutes, and a red one means the product is broken.

## Decisions
- A full run stays under 15 minutes on the shared machine; 2 to 5 is the wish (owner, 2026-12-13).
- Sleeps and polling loops in tests are banned, with one exception: a check that can't be done better (owner, 2026-12-22). This ticket has the lab's; [TP-349](TP-349-tests-without-sleeps.md) has the rest.
- A test goes only if it can't fail for a product reason. No product check is lost for speed.
- Tests that judge speed don't run with the others; they run alone, by hand.

## Won't handle
- Nothing yet.

## Done when
A full lab run on `master` passes three times in a row within the budget, on the shared machine. Lab tests of connections have delay, loss and a rate limit unless they say why not.

## Notes
- Known to fail or stall without a product reason: the teardown limit of `docker compose down` on a busy machine; `TestHarnessNodePoolRetiresWhatALeftoverSpoils` (962 s once); the marker race in lab/agentlock_test.go; `TestAnApplyWithNoLinkUpKeepsTheMTU`, `TestStreamsAreHandedOver`, `TestOverlayRoutesLeaveTheRestToAnotherVPN`, `TestListenersFollowTheConfig`, `TestLongWaiterGivesWayToDefaultThatJoinsLater`.
- Missing: a test that links stay up under steady traffic at production timings.
- The last full run before this: 18m21s, both streams, `TestOutsideTools` alone 7m38s of it (another run).

## Log
- 2026-12-22 created in backlog; absorbs TP-307, TP-214, TP-162, TP-173, TP-268
- 2026-12-23 split: the unit tests' sleeps and the lint rule are TP-349
- 2026-12-23 backlog → in-progress — owner: agent-tp-346, branch: tp-346-lab-in-minutes
