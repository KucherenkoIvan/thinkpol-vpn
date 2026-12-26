---
id: TP-367
title: "A member's address never leaves a server in a container"
milestone: M4
area: agent
stream: core
repo: thinkpol-vpn
size: S
depends_on: [TP-348]
refs: [docs/design/server-agent.md#container-mode]
owner: orchestrator
branch: tp-367-no-member-address
---

## Goal
In container mode, what a member sends for a connection the server no longer knows (after a restart, for example) is dropped, as it already is in namespaces mode. Today such a packet skips the masquerade and leaves the server with the member's overlay address as its source.

## Decisions
- The same rule as namespaces mode has: what conntrack can't place (invalid, untracked) from a space is dropped before anything is accepted.

## Won't handle
- The connection itself: it is gone with the restart, and the member's system gives up on it or opens a new one.

## Done when
A test sends the end of an unknown TCP connection from a member through an exit, in both modes: nothing of it leaves by the exit. It fails in container mode without the rule.

## Log
- 2026-12-26 found on a test server after its restart: a phone's old connection sent its last packets out with the phone's overlay address
- 2026-12-26 in-progress, owner: orchestrator, branch: tp-367-no-member-address
- 2026-12-26 the runbook also says what a tunnel made inside the container needs when its peer has a private address: found on the same test server, no code
- 2026-12-26 reviewed twice, no defects; the runbook's example is a prefix now, as the setting takes no bare address
- 2026-12-26 in-progress → done, merged: lint, unit tests, ten repeats and the full lab pass
