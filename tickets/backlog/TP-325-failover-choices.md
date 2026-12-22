---
id: TP-325
title: "Choosing how eagerly a device switches connections"
milestone: M3
area: dataplane/path
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-322, TP-313]
refs: [docs/design/link-health.md#failover-modes]
owner: ""
branch: ""
---

## Goal
A member can have a backup connection found or kept open in advance (`failover`: `probe`, `warm`), and a device can move off a degraded transport (`skip_when_degraded`).

## Decisions
- Designed and approved in docs/design/link-health.md (owner, 2026-12-12). Everything is off by default.

## Won't handle
- Nothing yet.

## Done when
With `warm` on, killing the active connection in the lab moves traffic at once.

## Notes
- Ask the owner before starting whether it is still wanted: it adds settings nobody uses yet (rule of 2026-12-22).
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-325-h5-failover-modes.md`, `git show 6005a763:tickets/backlog/TP-324-h4-skip-when-degraded.md`. Where they differ, this ticket wins.

## Log
- 2026-12-12 created in backlog (link-health r6, approved by the owner 2026-12-12)
- 2026-12-22 rewritten as one feature; absorbs TP-324
