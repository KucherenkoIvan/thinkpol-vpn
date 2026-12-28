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
- A new gate checks every `reality` listener's site again before it serves. A site that is unreachable just then keeps its listener closed until it is back, and up to 2 minutes longer: keeping what the last gate learned of it would be new state.
- A gate that was taken over can take 512 MB with each process it starts; the kernel ends it first when memory runs out. A cgroup for it comes with the workers' (TP-067).
- A gate that was taken over can hold up each new map for 45 s, and keep a port from the next gate with a connection it handed over (RR37).
- A host whose own firewall takes a listener's port out of conntrack (`notrack`) cuts its connections: the gate's rules go by conntrack.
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
  - The gate runs with the bounds of a transport's program: 512 MB of data a process, 256 threads, no core dump, first to go when memory runs out.
  - What REALITY learned of a site's records goes with every connection, and the worker checks it: a record length below 16 made REALITY's server panic. What is malformed from the gate is dropped where it arrives.
  - The firewall's table of 8 spaces no longer fit the kernel's answers into the default buffer (it nearly didn't before): it has a larger one.
  - Binding as the gate's user makes the supervisor undumpable to the kernel, so reading its `/proc` entries takes SYS_PTRACE.
- 2026-12-28 reviewed once by two reviewers, findings answered. Fixed:
  - Closing a descriptor can wait as long as whoever sent it likes (SO_LINGER), so a gate taken over could hang the supervisor and a worker for good. It answers the supervisor over a pipe now, which carries no descriptors, and its socket there refuses what it sends; in a worker nothing waits for the closing of what it sent, handed-over connections included.
  - A connection handed over with SO_REUSEADDR taken back kept the port from the next gate: the worker sets it again.
  - The checks of a site that is down came every 5 s, a period to see on the server's uplink (RR66): a random 3 to 7 s.
  - The gate's user was among the workers' (the 9,999th space's): it is below them all.
  - It got the options of every transport, a plugin's too: only those of its listeners.
  - Its limits are one function with the programs', and it is the first the kernel ends when memory runs out.
  - Went: the count of dropped messages that nothing read, and the test of the re-checks where the agent no longer does them (the gate has it).
- 2026-12-28 in-progress → review — make lint, make test and the full lab pass on the merged branch, the race detector on every changed package. Not verified: a real server
- 2026-12-28 review → done: merged. The full lab ran on 7b897d35; what came after it is tickets and docs
