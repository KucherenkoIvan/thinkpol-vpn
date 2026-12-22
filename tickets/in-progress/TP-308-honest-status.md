---
id: TP-308
title: "`thinkpol status` tells the truth"
milestone: M3
area: agent
stream: clients
repo: thinkpol-vpn
size: M
depends_on: []
refs: [docs/design/api-overview-reference.md#status]
owner: agent-tp-308
branch: tp-308-honest-status
---

## Goal
Status says whether anything answers, not only that the local side is up, and a server shows its links as a device does.

## Decisions
- `state` becomes `tunnel`, with `stopped`, `starting`, `running`, `retrying`, `removed` and `serving`. A new `reach` line says which relays answer (owner, 2026-12-05).
- No old names are kept.

## Won't handle
- Nothing yet.

## Done when
With no relay answering, a device shows `tunnel: running` and `reach: none (no relay answers)`. On a server, `thinkpol status` lists its links and drop counters. With the service down, it says so in words.

## Notes
- When the service is down it printed a raw gRPC error once on a Mac (from TP-295).
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-308-status-says-running.md`, `git show 6005a763:tickets/backlog/TP-336-relay-status-data-plane.md`. Where they differ, this ticket wins.

## Log
- 2026-12-05 created in backlog (owner decision on status wording)
- 2026-12-22 rewritten as one feature; absorbs TP-336
- 2026-12-22 backlog → in-progress — owner: agent-tp-308, branch: tp-308-honest-status
