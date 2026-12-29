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

- Two orders close a member's connection at a start, and both end in that EOF. Under load, with other packages' tests beside it, `TestRealitySpacesShareAListener` failed so 5 times in 3,300 runs.
- The first is a fault, and fixed: a worker that started while the gate did was given its sockets to the gate twice, as a new worker and because the gate had started. The second pair replaced the first, and a connection that the gate had put into the first was closed unread. Every start is that order; what has to come between the two is a connection. Now a worker process is connected to a gate once (`gateHost.connect`), its listeners told first.
- A worker that closes a connection it was handed, for the site's records or its connection to the site are missing, says so in its log. It did so silently.
- The second is what the failing runs' timelines show: the gate served already, a worker became ready, the test dialled 5 ms later, and the gate took the worker's sockets another 8 ms after that. It had no worker for the connection and closed it, which it counts. That is no fault (see Won't handle): nothing tells a member that a worker is ready, and one that dials before it is closed the same way. The tests took "ready" for "the gate has it"; they wait for what the gate sends the worker now.
- The same runs had one failure of the test worker's own: it opened its listener before it had its peers, and an open listener takes later ones a moment after they are set. The real worker opens after its first map; now the test's does too.

## Won't handle
In each the far end sees its connection end, and a member's device dials again, within a second after a first failure.
- A connection that comes before the gate has its space's worker: at a server's start, after a worker's restart, or for a moment with a new gate. Counted (`streams_refused`). Holding it would need a queue with a bound and a timer.
- A connection that a gate is still routing, or that waits unread in a worker's socket, when that gate ends or its list of listeners changes.
- A connection of a member that a running server has just been told of: the gate knows the new links before the worker does, by the time that the firewall's tables take. The worker sends it to the site, or, if it is the space's first link of that transport, closes it and counts it (`shared_unknown_listener`).

## Done when
- The place where the connection is closed is known and has a test that fails without the fix.

## Log
- 2026-12-29 created in backlog, from TP-435's full lab
- 2026-12-29 backlog → in-progress — owner: agent-first-connection, branch: tp-437-first-connection
- 2026-12-29 in-progress → review — two reviewers, no fault found; the test was made smaller and a worker is told its listeners in one place. Not run: the full lab
- 2026-12-29 review → done — merged; the full lab passes on the branch's last commit
