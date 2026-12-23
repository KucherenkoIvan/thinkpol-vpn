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
- A relay whose config stops listing `relay` before the map does: it still takes its links and drops what it should relay, and devices don't route around it (RR48). Nothing leaks.
- A device's link left with no endpoint shows as `entries_skipped` beside `transport_not_allowed`.
- On a server each thing left out is logged twice, by the supervisor and by the worker.

## Done when
In the lab: a server whose map asks for a role its config doesn't list runs without it, says so in status, and still takes the map's other changes.

## Notes
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-312-map-intersect-config.md`. Where they differ, this ticket wins.

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
- 2026-12-22 rewritten as one feature
- 2026-12-23 backlog → in-progress — owner: agent-tp-312, branch: tp-312-map-within-config
- 2026-12-23 in-progress → review — reviewed by Grok and go-paranoid, every finding answered. Corrected with it: RR42 removed, overlay.md, security.md, configuration.md, api-overview.md. A server whose map has no server part now idles (`mode_mismatch`), as the table says. On 71533644 `make lint`, `make test` and 15 lab tests (server, relay, exit, DNS, kill switch, service, container) pass; the full `make lab-test` ran on f7f1a2d0, before the review's fixes, and failed only `TestNotSentLowatKeepsThroughput` (known, TP-346). For the owner: the PRD's "The node's own configuration caps the map" still says that a map asking for more leaves a starting node down and a running one on its last accepted capabilities; D1 replaced that. Not run on a real macOS or Windows device
- 2026-12-23 review → done — merged to master
