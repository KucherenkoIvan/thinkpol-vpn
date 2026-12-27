---
id: TP-384
title: "A device has one loop, and its rules a package of their own"
milestone: M5
area: agent
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-381, TP-383]
refs: [docs/design/overlay.md#node-agent]
owner: ""
branch: ""
---

## Goal
A change to connecting is made once. Today `Node.awaitSection` (no place in the map) and `runner.loop` (a place) both take connect requests, choices, maps and kill switch ticks, each with handlers of its own.

## Decisions
- The owner, 2026-12-27: all of the agent's clean-up, in small steps that merge one by one. No rewrite.
- `internal/agent/domain` holds what the space's rules are and does no I/O: here the mode, the connection with its states (a server's too, which exist only as a `switch` in the status now) and membership (the current map, removed, wrong kind, left out; taking a map says what happened and the caller logs). It imports `netmap`, `join`, `lists` and `rules`; depguard holds that from its first commit. New code there gets the time as a parameter.
- Then one loop: having no place in the map is a state of it.
- First the package, merged and tested, then the loop.
- What members see doesn't change, and the kill switch never opens in between.

## Won't handle
- go-kernel's folder tree inside the agent: it would hold one folder on each level.
- The engine, `path`, `reality` and the supervisor.

## Done when
There is one loop and one handler for each request, and the second set is gone. The connection's states stand in one table in `doc.go`. A removed and re-added device, a quit, a mode change and a crash at each step behave as before in the full lab, and the agent has fewer lines than before.

## Log
- 2026-12-27 created in backlog
