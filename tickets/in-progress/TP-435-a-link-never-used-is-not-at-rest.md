---
id: TP-435
title: "A link that never connected doesn't read \"at rest\""
milestone: M5
area: agent, desktop app, phone app
stream: clients
repo: thinkpol-vpn
size: S
depends_on: [TP-433]
refs: [docs/design/path-liveness.md#idle-and-double-failure, docs/design/desktop-client.md#the-desktop-app]
owner: agent-link-states
branch: tp-435-link-states
---

## Goal
The window says "at rest", with the green dot, only of a link that was up and has gone quiet. Today it says so of a direct link nobody has used yet, though nobody knows whether it can be had, and of a link at rest while it is being dialed again.

## Decisions
- Reported by the owner on 2026-12-29: a link that hasn't started yet reads as suspended before it gets to connect.
- The status tells four things apart when a link isn't up: at rest (it was up), being dialed now, never used, and failed. The first is as today, and so is the last.
- When links are dialed doesn't change: a direct link still waits for its first traffic (`internal/dataplane/path/doc.go`, "Suspended links").
- Neither a link never used nor one being dialed for the first time is a problem to health, as today.
- In both apps: "connecting…" for one being dialed and "not used yet" for one never used, both with a grey dot.

## Done when
In a test on the fake clock, a direct link reads as never used after the start, as being dialed from its first packet on, then up, then at rest, then as being dialed again; one whose first dial fails reads as failed. Both apps show each of these.

## Log
- 2026-12-29 created in backlog
- 2026-12-29 backlog → in-progress — owner: agent-link-states, branch: tp-435-link-states
