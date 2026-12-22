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
