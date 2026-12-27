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
- What serves a space on a closed off node (`serverSpaces.run`) stays a loop of its own beside the device's: it has no engine, no kill switch and no member's request, and brings its supervisor to the newest map. It takes a map by the same use case.
- The status and diagnose stay where they are. The status asks no aggregate: it is put together from what the loop last showed and what the engine says, whose types are the data plane's until TP-386.
- Plugins: TP-406.
- What only the node's own goroutine may call (`Begin`, `End`, `TakeMap`, `Retry`) is reachable on the exported `Node`, by the use cases it embeds (go-paranoid). Nothing calls it from elsewhere.
- A start that fails on a member's Connect sets a retry that then finds nothing to do, 5 s later (go-paranoid).

## Done when
There is one loop and one handler for each request, and the second set is gone. The full lab passes, and the agent has fewer lines than before.

## Log
- 2026-12-27 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-tp-404, branch: tp-404-one-loop
- 2026-12-28 changed on purpose, all small:
  - A device that starts out of its map and later gets a place in it, and whose data plane then fails to start, tries again behind its kill switch. Before, the node ended and the service started it anew.
  - A member's machine that starts on a map asking it to serve, and is then removed, clears what a crashed run left. Before, only its kill switch followed (TP-384's "Won't handle").
  - A choice is checked, stored and followed in one turn of the loop. Two entry nodes turned off at once are now a disconnect (TP-385's "Won't handle"), a caller who leaves before the turn changed nothing, and a refusal waits for its turn too. A kill switch toggle goes the same way.
  - Joining is over at its deadline also while the transports can't be made.
  - A closed off node that starts removed starts its supervisor and its programs, with no space to serve, as one removed while it runs. Before, both waited for a map with a place.
- 2026-12-28 in-progress → review — `make lint`, `make test` and the full lab pass on the merged code. Two full lab runs before that failed, each on other tests: `TestOutsideTools` (nDPI took reality's traffic for a tunnel), then `TestCoalescingReachesEveryWriter` and `TestAFailedUpdatePutsTheInstalledBinaryBack`. The machine was busy both times and this change touches none of what they test; alone `TestOutsideTools` passes 5 times of 5, and the last full run passed whole. `-race` passes on the agent's packages but for `TestAKilledUpdatesChildHoldsTheLock` (`internal/agent/service`), which races with itself on `master` too. Not checked: a real macOS or Windows machine. go-paranoid's and Grok's findings are fixed, or under "Won't handle". Not met: package `agent` is some 800 lines shorter, but with the use cases and their ports the agent is about 150 lines longer than before, tests aside.
- 2026-12-28 review → done — merged into `master` with Go 1.27.5 (TP-411) under it: lint, unit tests, race tests and the full lab (7m30s) pass on that tree. The agent is not shorter than before; accepted, since the second loop and its handlers are gone
