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
owner: ""
branch: ""
---

## Goal
What a member may choose and how a machine joins are rules that can be read and tested without files or a network, and one adapter reads and writes the space's folder.

## Decisions
- The owner, 2026-12-27: all of the agent's clean-up.
- **Choices** (domain): exit, transport, mode, split tunnel, kill switch. It checks a choice against the section, not against the status. Joining writes them the same way.
- **Joining** (domain): kept, refused, decided, ended, with its three time rules.
- **The space's folder** is a port of the agent with one adapter: map, keys, trust, choices, join record. The protobuf stays inside it. Checking and opening a map is written once.
- **A refusal is an error of the transport port**, so any transport can report one, a plugin's too. Joining no longer knows `reality`.

## Done when
No file of the agent's use cases opens a file of the space or changes a protobuf message. Joining's time rules have tests without a network. A test plugin that refuses ends a join as `reality` does.

## Log
- 2026-12-27 created in backlog
