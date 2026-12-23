---
id: TP-338
title: "reality is fast by default"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: M
depends_on: [TP-304, TP-310, TP-345]
refs: [docs/design/transports.md#transports]
owner: agent-tp-338
branch: tp-338-fast-by-default
---

## Goal
Packing small packets together (`coalesce`) is on by default for `reality`. In the lab it raised throughput from 223 to 691 Mbit/s.

## Decisions
- Turning it on by default needs the owner's yes.

## Won't handle
- Nothing yet.

## Done when
A new node gets the speed without a setting, and its record sizes are shown next to a real browser's bulk download.

## Notes
- TP-337's branch `tp-337-coalesce-gate-1` measured this against the lab's old censor. It is not merged; TP-345 replaces that censor.
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-338-coalesce-gate-2-record-sizes.md`, `git show 6005a763:tickets/backlog/TP-337-coalesce-gate-1-censor-matrix.md`. Where they differ, this ticket wins.

## Log
- 2026-12-13 created in backlog (TP-304 design r5, approved by the owner 2026-12-13)
- 2026-12-13 docs: depends on TP-310 (owner, 2026-12-13: the order coalescing, configuration revision, Windows)
- 2026-12-17 from TP-304's review: the start of a transfer after an idle spell is judged too
- 2026-12-22 rewritten as one feature; absorbs TP-337
- 2026-12-23 backlog → in-progress — owner: agent-tp-338, branch: tp-338-fast-by-default; measured and built, but not merged before the owner says yes
