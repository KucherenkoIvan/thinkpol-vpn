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

- Cause: a worker was given sockets to the gate as a new worker, and once more because the gate had started, both when it started while the gate did. The second pair replaced the first, and a connection the gate had put into the first was closed unread. A server's start is that order: its spaces and its listeners are set one after the other. Under load, with other packages' tests beside it, `TestRealitySpacesShareAListener` hit it in 1 of 150 runs on master.
- Fixed where the sockets are given: once per worker process and gate (`gateHost.connect`), the listeners told first.
- The same 150 runs had one more failure, the test worker's own: it opened its listener before it had its peers, and an open listener takes later ones a moment after they are set. The real worker opens after its first map; now the test's does too.

## Won't handle
In each the far end sees its connection end, and a member's device dials again within a second.
- A connection that a gate is still routing, or that waits unread in a worker's socket, when that gate ends or its list of listeners changes.
- A connection that comes before its space's worker is ready, or before a running worker has its sockets to a new gate: counted (`streams_refused`).

## Done when
- The place where the connection is closed is known and has a test that fails without the fix.

## Log
- 2026-12-29 created in backlog, from TP-435's full lab
- 2026-12-29 backlog → in-progress — owner: agent-first-connection, branch: tp-437-first-connection
