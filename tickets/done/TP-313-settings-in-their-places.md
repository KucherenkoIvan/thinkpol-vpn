---
id: TP-313
title: "Settings in their final places: config, space, preferences, cache"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-310]
refs: [docs/design/configuration.md#four-places]
owner: agent-tp-313
branch: tp-313-settings-places
---

## Goal
A node keeps its configuration, its space's files, the member's choices and its cache in four separate places, each protected and each wiped for its own reason. `preferences.pb` replaces `device.json`.

## Decisions
- Designed and approved in docs/design/config-revision.md (owner, 2026-12-11).
- Nothing from the old layout is migrated or read.

## Won't handle
- `failover` in `preferences.pb` (TP-325), and the member's own `routing_rules`: no command sets them. `device.defaults.routing_rules` acts.
- `diag` doesn't print `preferences.pb`: `status` shows every choice in effect.
- A split tunnel this binary doesn't know (a newer one's) runs as `off` without a word in the status but `off` itself.
- A list file others may read or write (a blob, a seed) is only not used, with a log line; the directories stop the start.

## Done when
A fresh node starts from the new layout on Linux and macOS, refuses files others can read or write, and keeps a member's choices across a restart. `thinkpol split-tunnel` replaces `rules preset`. configuration.md describes what was built.

## Notes
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-313-four-places.md`, `git show 6005a763:tickets/backlog/TP-314-preferences-pb.md`, `git show 6005a763:tickets/backlog/TP-318-config-revision-docs.md`. Where they differ, this ticket wins.

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
- 2026-12-22 rewritten as one feature; absorbs TP-314, TP-318
- 2026-12-23 backlog → in-progress — owner: agent-tp-313, branch: tp-313-settings-places
- 2026-12-23 review by Grok and go-paranoid, every finding answered. Fixed: the status JSON is at `schema_version` 6 (its fields were renamed), `up` exits 77 on a cache it may not read and `config init` on a directory it may not write (both were 1), refs of done tickets that named moved headings, stale names in docs and comments. Not done: one write path shared with `trusteddir.WriteFile`, whose write isn't synced to the directory
- 2026-12-23 in-progress → review — merged with TP-312, TP-322, TP-340 and TP-345. `make lint` and `make test` pass; the lab tests of settings, service, rollback, kill switch, routes, DNS, containers, lists and TP-312's pass, and `./internal/agent/...` and `./cmd/thinkpol` as root in a lab node. Not run: the whole `make lab-test`, `TestOutsideTools`, an install on a real Mac, and the runbook's move of a node from the old layout
- 2026-12-23 review → done — merged to master
