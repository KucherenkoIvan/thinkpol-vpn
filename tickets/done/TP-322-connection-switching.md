---
id: TP-322
title: "Connection switching: one simple rule for lost, slow and better connections"
milestone: M3
area: dataplane/path
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-320]
refs: [docs/design/link-health.md#the-endpoint-rule-and-cooldowns]
owner: agent-tp-322
branch: tp-322-connection-switching
---

## Goal
One small piece of code decides when a node moves to another connection: when one dies, when it stays lossy, and when a better one is back. Chains are built on top of it.

## Decisions
- The rule and its cooldowns are in the approved design (owner, 2026-12-12), docs/design/link-health.md.
- No trial of the new connection against the old one: a lossy connection is replaced, at most 4 times an hour (owner, 2026-12-11).
- It replaces `redial.go` and `prefer.go` and should come out smaller than the two together.

## Won't handle
- A replacement that turns out just as lossy: it stays until the next try.
- Different failover modes and moving off a degraded transport: TP-325.
- A transport that reports `down` while a move is under way (up to 16 s): the link is closed once the move is over. None reports it yet (RR75).
- A link that dies while an earlier endpoint is being tried: that endpoint counts as failed, so it may be passed over once.
- An endpoint that lets connections up and then swallows their packets: a pause of 2.0–4.5 s per try, at most every 5 minutes or so (RR71).

## Done when
In the lab, on a bad network: a dead connection moves on by itself, a lossy one is replaced, and a transfer survives both. The path package has fewer lines than before and its tests run on a fake clock with no sleeps.

## Notes
- The path tests that fail now and then (`TestALinkWhoseOldConnectionKeepsClosingMidTrialDoesntChurn`, `TestATryOnALinkOlderThanTheShadowBoundIsJudged`, `TestAReattachedFarEndIsAckedAfresh`) go or move to the fake clock here.
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-322-h3a-neighbour-machine.md`, `git show 6005a763:tickets/backlog/TP-321-h2-one-clock.md`, `git show 6005a763:tickets/backlog/TP-323-h3b-redial-in-machine.md`. Where they differ, this ticket wins.

## Log
- 2026-12-12 created in backlog (link-health r6, approved by the owner 2026-12-12)
- 2026-12-17 three `down` orderings from TP-320's review added to the acceptance
- 2026-12-22 rewritten as one feature; absorbs TP-321, TP-323
- 2026-12-22 backlog → in-progress — owner: agent-tp-322, branch: tp-322-connection-switching
- 2026-12-23 left out of the approved r6, for the owner to confirm: the 3 s proof before a move (it moves once the new connection answered) and the 30 s keep (10 s); the second, 16-minute cooldown ladder (one, 2 s to 5 min); longer waits after replacements that didn't help (the hourly cap is enough); cooldowns and the connection surviving a map edit (an edit reconnects, as before); `links.return_after` and `transports.udp.redial` (removed: a config.json that has them, as `config init` wrote it, is refused until they are deleted); the last action and the cooldowns in the status; a server retiring a credential's second link after 3.5 min.
- 2026-12-23 in-progress → review — `dial.go` replaces `redial.go` and `prefer.go`: the path package went from 4,723 to 3,853 lines, its tests from 8,129 to about 6,200, all on the fake clock. `TestAReattachedFarEndIsAckedAfresh`: the test was wrong (it re-attached while the old link's last frame was on its way); 300 runs with `-race` pass. On cdc4ca5c: `make lint` and `make test` 0; full `make lab-test`: every test passed but `TestNotSentLowatKeepsThroughput` (a known flake on a loaded machine; alone it failed once and passed once), over its time budget with another lab beside it. In the lab, 40 ms, 0.5 % loss, 10 Mbit/s, under one TCP upload (4 runs): a lossy connection replaced in 19–25 s, a dead one on `udp` in 2.7–3.3 s, back on `reality` in 0.7–5.9 s, no pause over 0.51 s while moving. Not checked: a real lossy path, macOS's counters under real loss, Windows (reads none).
- 2026-12-23 merged `master` with TP-308 (81735d2d): the status JSON is at `schema_version` 5, a neighbour's `redials` instead of its three counters; the text view shows none. On it: `make lint`, `make test` 0; lab: `TestConnectionsSwitchOnABadNetwork`, `TestASaturatedCleanUplinkDoesNotRedial`, `TestLinksUnderTraffic`, `TestChains`, `TestLocalAPI`, `TestDiagShowsWhatTheHostHolds` pass. The full lab run wasn't repeated after the merge.
- 2026-12-23 review → done: merged to `master`
