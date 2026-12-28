---
id: TP-437
title: "The first connection to a shared reality listener is rarely dropped"
milestone: M5
area: agent/gate, agent/supervisor
stream: core
repo: thinkpol-vpn
size: S
depends_on: []
refs: []
owner: agent-first-connection
branch: tp-437-first-connection
---

## Goal
A member's first connection after a server's shared listener opens is served, not closed.

## Notes
- Seen once: `TestRealitySpacesShareAListener` in the full lab of 2026-12-29, `reality: TLS handshake: EOF` at the first dial, 0.3 s after the start. Both workers had said that they serve the listener, and the worker of that space had been told its listeners twice.
- It passed in every earlier lab whose log is kept, and 300 times in a row with little else on the machine.
- TP-278 closed the same gap while the supervisor served the listeners itself. They are the gate's now, a process of its own that the workers are connected to.
- What it costs: one failed dial, and the device dials again.

## Done when
- The place where the connection is closed is known and has a test that fails without the fix.

## Log
- 2026-12-29 created in backlog, from TP-435's full lab
- 2026-12-29 backlog → in-progress — owner: agent-first-connection, branch: tp-437-first-connection
