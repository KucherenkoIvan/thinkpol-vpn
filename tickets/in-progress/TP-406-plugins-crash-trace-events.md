---
id: TP-406
title: "Plugins and the crash trace reach the system through ports"
milestone: M5
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-404]
refs: [docs/design/overlay.md#node-agent]
owner: "agent-core"
branch: "tp-406-plugins-and-crash-trace"
---

## Goal
The rules for installing a plugin and for keeping a crash trace can be tested without files. Today `plugins.go` and `crashtrace*.go` reach files and system calls in 19 places.

## Decisions
- The owner, 2026-12-27: the agent gets go-kernel's layout, in steps that merge one by one, each after a full lab run of its own. go-kernel's checker is the bar: no finding in the packages this step makes. An exception says its reason in the code; code isn't bent to please the tool.
- What members see doesn't change, and the kill switch never opens, not for a moment.
- What a plugin must answer before it is installed, and that a server keeps no trace, are rules of the agent. The files and system calls are `adapters/plugins` and `adapters/crashtrace`, a port each.
- `events.go` and `Node.Subscribe` have only tests as listeners: the domain's events (TP-384) replace them, or they go.

## Done when
Both sets of rules have tests without files, and installing, removing and a plugin's crash behave as before in the lab.

## Log
- 2026-12-27 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-core, branch: tp-406-plugins-and-crash-trace, cut from TP-404, which it depends on, before that was merged
