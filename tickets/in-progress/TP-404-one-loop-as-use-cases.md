---
id: TP-404
title: "A node has one loop, and what it does are use cases"
milestone: M5
area: agent
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-385]
refs: [docs/design/overlay.md#node-agent]
owner: agent-tp-404
branch: tp-404-one-loop
---

## Goal
A change to connecting is made once. Today `Node.awaitSection` (no place in the map) and `runner.loop` (a place) both take connect requests, choices, maps and kill switch ticks, each with handlers of its own.

## Decisions
- The owner, 2026-12-27: the agent gets go-kernel's layout, in steps that merge one by one, each after a full lab run of its own. go-kernel's checker is the bar: no finding in the packages this step makes. An exception says its reason in the code; code isn't bent to please the tool.
- What members see doesn't change, and the kill switch never opens, not for a moment.
- One loop: having no place in the map is a state of the connection.
- What the loop is asked for are use cases in `application/usecases`: connect, choose, join, take a map, status, plugins, diagnose. Each is one file with what it needs as ports in `application/ports`.
- Status and health are put together from what the domain and the ports say, by a query. A query never works on an aggregate.
- The largest step of all. The loop changes only once the use cases stand and are tested; two merges are fine if the first is whole by itself.

## Won't handle
- The ports' types: they may still be the adapters' own until TP-386.

## Done when
There is one loop and one handler for each request, and the second set is gone. The full lab passes, and the agent has fewer lines than before.

## Log
- 2026-12-27 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-tp-404, branch: tp-404-one-loop
