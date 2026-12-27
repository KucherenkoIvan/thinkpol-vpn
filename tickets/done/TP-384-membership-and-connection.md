---
id: TP-384
title: "The rules of membership and connection are a domain"
milestone: M5
area: agent
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-395]
refs: [docs/design/overlay.md#node-agent]
owner: agent-tp-384
branch: tp-384-membership-and-connection
---

## Goal
What a node is in a space and how it is connected are rules that can be read in one place and tested without files, a network or a loop. Today they are spread over `node.go`, `dataplane.go`, `place.go`, `connection.go` and `killswitch.go`, between file writes and system calls. This is the first step; the use cases follow with TP-404.

## Decisions
- The owner, 2026-12-27: the agent gets go-kernel's layout, in steps that merge one by one, each after a full lab run of its own. go-kernel's checker is the bar: no finding in the packages this step makes. An exception says its reason in the code; code isn't bent to please the tool.
- What members see doesn't change, and the kill switch never opens, not for a moment.
- `internal/agent/domain` holds:
  - **membership:** the current map, what taking a newer one means (applied, older, removed, parts of it rejected);
  - **the connection:** its states and what leads from one to the next, one table for devices and for nodes that run closed off; quitting and starting again as recorded;
  - **what may leave** while the kill switch is on: the rule, not pf or nftables marks.
- No files, no network, no system calls, no logging; the time is a parameter. What happened is an event the domain records, and the caller logs it. Its errors are types with go-kernel's `ddd.DomainError`.
- It may import `netmap`, `lists` and `internal/dataplane/rules`; each says so in its code.
- `Node.awaitSection` and `runner.loop` both stay for now and ask the domain. Nothing decides beside it.

## Won't handle
- A member's choices, what the machine's owner allows, and joining: TP-385.
- One loop instead of two: TP-404.
- A member's machine that starts on a map asking it to serve, and is then removed: its kill switch follows at once, but the resolver configuration and the routes that a crashed run left stay until a map fits, a quit or a rollback, as before (go-paranoid).
- The state shown as `removed` covers a mismatch too, as before: another word would change what members see (go-paranoid, Grok).
- `report.inUse` asks its own copy of removed and mismatch: Status is read beside the loop, which TP-404 rebuilds (go-paranoid).

## Done when
The states and what leads between them stand in one table of the domain's `doc.go`, and its tests walk through them without a goroutine. Tests that reached a rule only through a whole node go. A removed and re-added device, a quit, a change of mode and a crash at each step behave as before in the full lab.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 rewritten to the plan the owner approved (go-kernel's layout for the agent, step by step)
- 2026-12-27 backlog → in-progress — owner: agent-tp-384, branch: tp-384-membership-and-connection
- 2026-12-28 in-progress → review — lint, unit tests and the full lab pass. `-race` passes on the agent's packages but for `TestAKilledUpdatesChildHoldsTheLock` (`internal/agent/service`), which races with itself on `master` too. Not checked: a real macOS or Windows machine. Changed on purpose: a device that waits removed and then gets a map asking it to serve keeps enforcing its kill switch, as a running one did. Docs corrected: DESIGN.md, overlay.md, glossary.md, api-overview.md and the docs of `agent` and `localapi`. The change adds lines in all, though the agent's own files shrink.
- 2026-12-28 review → done — merged into `master` after go-paranoid's and Grok's reviews and the author's full lab run on this tree
