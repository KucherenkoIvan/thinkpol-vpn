---
id: TP-385
title: "A member's choices, joining and the space's folder get a home"
milestone: M5
area: agent, transport
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-384]
refs: [docs/design/configuration.md#the-space-directory, docs/design/control-plane.md#a-device-joins-by-a-link]
owner: agent-tp-385
branch: tp-385-choices-joining-folder
---

## Goal
What a member may choose and how a machine joins are rules that can be tested without files or a network, and one adapter reads and writes the space's folder. Today every setter writes files itself.

## Decisions
- The owner, 2026-12-27: the agent gets go-kernel's layout, in steps that merge one by one, each after a full lab run of its own. go-kernel's checker is the bar: no finding in the packages this step makes. An exception says its reason in the code; code isn't bent to please the tool.
- What members see doesn't change, and the kill switch never opens, not for a moment.
- **Choices** (domain): exit, transports per node, mode, split tunnel, addresses, kill switch, connect at start. A choice is checked against the map's section, not against the status. What the machine's owner allows (`config.json`) limits it in the same place. Joining sets them the same way.
- **Joining** (domain): the join request is kept, rejected, decided or over, with its three time rules.
- **The space's folder** is one port, or one per use case that needs less, with one adapter, `adapters/folder`: map, keys, trust, choices, join record, the connect record. Protobuf stays inside it. Checking and opening a map is written once.
- **A refusal is an error of the transport port**, so any transport can report one, a plugin's too. Joining no longer knows `reality`.

## Won't handle
- The space's own place in the order of choices: TP-409, in `domain.Settle`.
- The agent's files still import the adapter directly, behind its ports: the composition root moves with TP-404, TP-386 and TP-406.
- Two `SetTransports` calls at the same moment for two servers that were both off can lose one of the two orders, as before: the check and the write aren't one step (go-paranoid).

## Done when
Nothing outside `adapters/folder` opens a file of the space or changes one of its protobuf messages. Joining's time rules have tests without a network. A test plugin that refuses ends a join as `reality` does. The full lab passes.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 rewritten to the plan the owner approved (go-kernel's layout for the agent, step by step)
- 2026-12-28 backlog → in-progress — owner: agent-tp-385, branch: tp-385-choices-joining-folder
- 2026-12-28 in-progress → review — lint, unit tests and the full lab pass; `-race` passes on the agent's packages but for `TestAKilledUpdatesChildHoldsTheLock` (`internal/agent/service`), which races with itself on `master` too. Not checked: a real macOS or Windows machine. go-paranoid's findings are fixed but the one under "Won't handle"; Grok had none. A plugin refuses a dial by gRPC's UNAUTHENTICATED, with no new field. A join makes its data directory again if somebody removed it. Docs corrected: DESIGN.md, glossary.md, writing-a-transport.md and the docs of `agent`, `localapi` and `service`. The change adds lines in all.
- 2026-12-28 review → done — merged into `master` after go-paranoid's and Grok's reviews and the author's full lab run on this tree
