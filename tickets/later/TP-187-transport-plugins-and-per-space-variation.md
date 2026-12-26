---
id: TP-187
title: "Built-in transports' settings vary per space"
milestone: later
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: epic
depends_on: [TP-087]
refs: [C6, docs/design/transports.md#settings-per-space-after-the-mvp]
owner: ""
branch: ""
---

## Goal
The built-in transports' settings vary per space, picked by the controller within safe ranges, as docs/design/transports.md "Settings per space (after the MVP)" records (owner, 2026-11-07), so deployments don't share one shape.

## Scope (split before starting)
- Padding and batching buckets, timing, record sizes, cover traffic, the imitated site, ports.

## Out of scope
- Transports as programs of their own: TP-369.

## Acceptance
- [ ] split into tickets, each with acceptance taken from the design section

## Notes
- Variation alone isn't the defence: generic "fully encrypted / unknown protocol" classifiers flag rare protocols; imitation of common traffic is the main defence.

## Log
- 2026-11-07 created in backlog (owner decision on transport plugins)
- 2026-12-26 transports as programs moved out to TP-369; what varies per space stays
