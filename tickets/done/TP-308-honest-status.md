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
- A worker's report over 64 KiB (a space of some 45 nodes, the PRD stops at 30): status says the worker's report can't be read. The rest of the status is there.
- A server's links are named by node id: its section holds no names of its peers.
- In the first 6 s of a dial, a relay that hasn't linked yet isn't counted: with two relays, `1 of 1` may show before `2 of 2`, and `none` before the first link.
- `via` names one relay, also where IPv4 and IPv6 leave through different ones; the peers' lines show both.
- A status read in the moment between a server's worker being ready and its data plane being up shows no links and no reason; the next one does.
- `reach` names a relay (`via`) only once a packet went to the internet through the tunnel, and never while that traffic stays outside it.

## Done when
With no relay answering, a device shows `tunnel: running` and `reach: none (no relay answers)`. On a server, `thinkpol status` lists its links and drop counters. With the service down, it says so in words.

## Notes
- When the service is down it printed a raw gRPC error once on a Mac (from TP-295).
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-308-status-says-running.md`, `git show 6005a763:tickets/backlog/TP-336-relay-status-data-plane.md`. Where they differ, this ticket wins.

- Health problem `disconnected` is now `stopped`: the same word as the tunnel's, so a status never says one thing twice in two ways.
- `removed` also covers a device its map makes a server; health's `mode_mismatch` tells the two apart.
- A server's data plane is its worker's word: shown, and of its problems only a failed Apply counts for the server's health.
- The enum in the proto was renamed with its numbers kept, so an old and a new agent read each other during an update. buf takes the rename for another type, so `proto/buf.yaml` ignores that one rule for that one file; the exception can go once this is on `master`.

## Log
- 2026-12-05 created in backlog (owner decision on status wording)
- 2026-12-22 rewritten as one feature; absorbs TP-336
- 2026-12-22 backlog → in-progress — owner: agent-tp-308, branch: tp-308-honest-status
- 2026-12-22 **breaking** for whoever reads `thinkpol status -json`: `connection` is now `tunnel` with new values, health's `disconnected` is `stopped`, `schema_version` is 4. The event `connected` is `tunnel_running`.
- 2026-12-23 in-progress → review — reviewed by Grok and go-paranoid, findings fixed or listed in "Won't handle"
- 2026-12-23 review → done: merged to `master`
