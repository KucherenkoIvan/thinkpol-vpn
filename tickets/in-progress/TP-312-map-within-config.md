---
id: TP-312
title: "A node never does more than its own config allows"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-310, TP-316, TP-308]
refs: [docs/design/config-revision.md#map-against-config-d1]
owner: agent-tp-312
branch: tp-312-map-within-config
---

## Goal
A node runs only what both the network map and its own `config.json` allow, and says what it left out. A map can never make a machine relay, exit or listen when its owner didn't allow it.

## Decisions
- The table of what is skipped or refused is in docs/design/config-revision.md (owner, 2026-12-11).
- What was left out is worked out each time and never stored.

## Won't handle
- The controller refusing such a map in advance: M4.

## Done when
In the lab: a server whose map asks for a role its config doesn't list runs without it, says so in status, and still takes the map's other changes.

## Notes
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-312-map-intersect-config.md`. Where they differ, this ticket wins.

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
- 2026-12-22 rewritten as one feature
- 2026-12-23 backlog → in-progress — owner: agent-tp-312, branch: tp-312-map-within-config
