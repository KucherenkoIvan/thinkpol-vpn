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
- Nothing yet.

## Won't handle
- Converting maps between versions: there is one version until the controller exists.

## Done when
The dev tooling writes a map with a chain in it, a node loads it, and a node refuses a map from a newer version with a message naming both versions.

## Notes
- An architecture question: bring the format to the owner before building.
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-199-version-the-map-schema-before-the-controller.md`. Where they differ, this ticket wins.

## Log
- 2026-11-08 created in backlog
- 2026-12-22 rewritten as one feature
