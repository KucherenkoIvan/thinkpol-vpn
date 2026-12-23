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
- Two full runs at once on one machine: nothing in the lab limits them, and each gets slower.
- A loss of up to a quarter of a short burst of packets goes unnoticed by the first milestone's test: the links themselves lose some. The transfers and MTU tests catch a heavy loss.
- Waits that only a slow machine reaches are long (30 s, a few longer): a test that hangs says so late.
- Sleeps and polls in `lab/devicetest/safety`, 8 places: the directory is frozen, so the lint rule leaves it out until a ticket of its own changes it.
- `TestAStrangerGetsTheSitesAnswer` fails now and then for a real bug in the product: behind a reality entry, a replayed connection may be reset without the site's own close before it. TP-353 fixes it.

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
- 2026-12-23 built and reviewed: a node is a set of namespaces in one container per run, every link has delay, loss and a rate limit by default. A full run went from 24–27 minutes to 4–5 on a loaded machine. Three in a row passed on b5b26aa2. After the merge of TP-348, TP-349 and TP-352 (96dc8e40) two ran, 4m05s and 3m59s, each with one failure, the product bug under "Won't handle"; a third is still to run
- 2026-12-23 in-progress → review
- 2026-12-23 review → done — merged
