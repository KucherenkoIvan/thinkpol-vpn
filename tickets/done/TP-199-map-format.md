---
id: TP-199
title: "The network map's format is settled before two sides build on it"
milestone: M3
area: netmap
stream: administration
repo: thinkpol-vpn
size: M
depends_on: []
refs: []
owner: ""
branch: ""
---

## Goal
The map can describe chains and hop lists, carries a version, and has a written rule for what a node does with a map newer or older than itself. Chains read it and the controller writes it, so it comes first.

## Decisions
- The format stays as it is. Newer maps are refused per section (`min_reader`) and per envelope (`format`), and new fields are ignored by older nodes: internal/netmap/doc.go, "Format changes".

## Won't handle
- Converting maps between versions: there is one version until the controller exists.

## Done when
The dev tooling writes a map with a chain in it, a node loads it, and a node refuses a map from a newer version with a message naming both versions.

## Notes
- Nothing had to be built: `Section` already has `chains`, `Peer.paths` and `Route.next_hops` lists, and the refusals are tested (`TestAReaderOneMapIsRefused`, envelope_test.go "format 2" and "newer reader needed").
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-199-version-the-map-schema-before-the-controller.md`. Where they differ, this ticket wins.

## Log
- 2026-11-08 created in backlog
- 2026-12-22 rewritten as one feature
- 2026-12-22 backlog → done: found already built when preparing chains; no code changed
