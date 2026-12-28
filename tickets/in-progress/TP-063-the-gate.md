---
id: TP-063
title: "The gate: no process with rights reads what strangers send to a server"
milestone: M5
area: agent, transports
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-396]
refs: [C2, N6, S1, docs/design/nodes.md#processes, docs/design/server-agent.md#server-agent-one-worker-per-space]
owner: "agent-tp-063"
branch: "tp-063-the-gate"
---

## Goal
On a node that runs closed off, whatever a stranger sends to a public port is read by the **gate**, a process of its own with no rights on the machine, in place of the supervisor's own reading (RR37). A member's Linux machine gets the same with TP-413.

## Decisions
- The owner, 2026-12-27, [step 3 of the design](../../docs/design/nodes.md#steps). It takes in TP-088, `reality`'s part.
- The gate takes the supervisor's place between the public sockets and the workers, so a datagram is copied as often as before. It has a user of its own and no capabilities.
- The supervisor binds the listening sockets, hands them over and closes its own. The gate gets, per transport, what checking a credential needs: `udp`'s link secrets, `reality`'s short ids and private key. No WireGuard key, no map, no names.
- It hands over what passed, and shows the rest the camouflage. For `reality` that is the connection itself, as the supervisor hands it to a worker today, so nothing is copied through the gate afterwards.
- `reality`'s check of its site when a listener opens moves too.
- What the gate says is checked as a stranger's: it can't end a worker, nor get one ended. So a worker that doesn't answer a list of listeners isn't killed for it any more.
- `udp`'s seal is symmetric, so a gate taken over can forge datagrams of the links it knows. WireGuard inside still refuses their contents. The gate's own confinement is the boundary (open since TP-125).
- Its user may send answers to what came in, TCP to the addresses of the listeners' sites, and UDP from the `udp` listeners' own ports: a server may speak first to a member at rest, whose flow conntrack has forgotten. Nothing else.
- A gate has one start: it is told everything then, and only the links and the workers change under it. A changed list of listeners, or an address that can be bound at last, is a new gate.
- Replay memory moves with the reading, and with it the rule for datagrams sealed before a start (TP-069).
- It crashes alone: `reality` links that are up go on, `udp` ones wait until it is back, and so do new ones.

## Won't handle
- After a member's valid hello, REALITY's server reads the site's answer in the worker, which has no rights outside its space.
- Fair share between spaces (RR38, TP-067). The interface nobody implements goes.
- New connections while the gate is down: refused, their dialers try again. Counters start from 0 with it, and are up to 5 s old.
- After a gate's restart the server can't speak first to a `udp` member at rest until that member's next datagram, minutes at most: whom it may answer is forgotten.
- A gate that froze is seen after 5 to 15 s, and `udp` links wait that long.
- A connection that comes before its space's worker is ready is closed, and its dialer tries again: the wait for all workers (TP-278) went.

## Done when
The supervisor reads no stranger's byte, in both isolation modes, and the lab shows it: the gate is killed, fed garbage and frozen, and nothing but new connections and `udp` links suffers, those for seconds. A stranger still gets the site's answer, with the same timing. What it carries isn't slower than before.

## Notes
- `reality`'s listener key stays the one exception to "only what checking needs": RR64.
- "Gatekeeper" in the docs and `internal/agent/supervisor/doc.go` becomes "gate", and the word enters the glossary here.

## Log
- 2026-10-13 created in backlog (TP-062)
- 2026-10-15 docs (backlog grooming): TP-069/TP-070 test re-home named in Notes
- 2026-10-15 docs (backlog grooming, review fixes): split note shortened
- 2026-10-15 docs (board op): rescoped to `udp` for M2 (decision 2026-10-15); TP-028 dropped from depends_on; `reality` → TP-088, `tls` part → TP-028
- 2026-11-07 milestone → later (owner's MVP cut: gatekeeper hardening: security after the concept)
- 2026-12-27 later → backlog, rewritten: the owner approved one rank of nodes, and the gate is its third step; takes in TP-088
- 2026-12-28 cut in two after its author read the code: a server here, a member's machine in TP-413
- 2026-12-28 backlog → in-progress — owner: agent-tp-063, branch: tp-063-the-gate (cut from TP-396's branch, about to be merged)
- 2026-12-28 built. In the lab, both isolation modes, links with delay, loss and a rate limit: with the gate fed junk, killed and frozen a `reality` link stays the same connection and is silent for 0.2 s at most; a `udp` link for 0.2, 0.6 and 11 to 16 s. A stranger gets the site's answer in every probe. Speed before and after: `reality` through a relay 351 and 382 against 354 and 380 Mbit/s, at 136 to 145 % of a CPU both; `udp` at a shared listener 141 against 143 Mbit/s one way, 85 (80 to 93) against 82 (78 to 84) echoed, seven runs each. Decided on the way:
  - The gate runs with bounds of its own: 512 MB of data, 256 threads, no core dump.
  - What REALITY learned of a site's records goes with every connection, and the worker checks it: a record length below 16 made REALITY's server panic. What is malformed from the gate is dropped where it arrives.
  - The firewall's table of 8 spaces no longer fit the kernel's answers into the default buffer (it nearly didn't before): it has a larger one.
  - Binding as the gate's user makes the supervisor undumpable to the kernel, so reading its `/proc` entries takes SYS_PTRACE.
