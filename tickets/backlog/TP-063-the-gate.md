---
id: TP-063
title: "The gate: no process with rights reads what strangers send"
milestone: M5
area: agent, transports
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-396]
refs: [C2, N6, S1, docs/design/nodes.md#processes, docs/design/server-agent.md#server-agent-one-worker-per-space]
owner: ""
branch: ""
---

## Goal
Any Linux node can let others in by `reality` and `udp`, while its member goes on using it. Whatever a stranger sends is read by the **gate**, a process of its own with no rights on the machine. A server gets the same, in place of the supervisor's own reading (RR37).

## Decisions
- The owner, 2026-12-27, [step 3 of the design](../../docs/design/nodes.md#steps). It takes in TP-088, `reality`'s part.
- It builds on what runs transport plugins: started and watched the same way, a user of its own, no capabilities.
- The gate gets the listening sockets, and per transport what checking a credential needs: `udp`'s link secrets, `reality`'s short ids and private key. No WireGuard key, no map, no names.
- It hands over what passed, and shows the rest the camouflage. For `reality` that is the connection itself, as the supervisor hands it to a worker today, so nothing is copied through the gate afterwards.
- `udp`'s seal is symmetric, so a gate taken over can forge datagrams of the links it knows. WireGuard inside still refuses their contents. The gate's own confinement is the boundary (open since TP-125).
- Replay memory moves with the reading, and with it the rule for datagrams sealed before a start (TP-069).
- It crashes alone: links that are up go on where the transport allows, new ones wait until it is back.

## Won't handle
- macOS and Windows: ingress is by `p2p` alone there.
- Fair share between spaces (RR38, TP-067).

## Done when
The process with rights reads no stranger's byte, on a server and on a member's Linux machine, and the lab shows it: the gate is killed, fed garbage and frozen, and nothing but new connections suffers. A stranger still gets the site's answer, with the same timing. What it carries isn't slower than before.

## Notes
- Its author starts with half a page on how sockets, datagrams and connections change hands, looked at before the code.
- `reality`'s listener key stays the one exception to "only what checking needs": RR64.
- "Gatekeeper" in the docs and `internal/agent/supervisor/doc.go` becomes "gate", and the word enters the glossary here.

## Log
- 2026-10-13 created in backlog (TP-062)
- 2026-10-15 docs (backlog grooming): TP-069/TP-070 test re-home named in Notes
- 2026-10-15 docs (backlog grooming, review fixes): split note shortened
- 2026-10-15 docs (board op): rescoped to `udp` for M2 (decision 2026-10-15); TP-028 dropped from depends_on; `reality` → TP-088, `tls` part → TP-028
- 2026-11-07 milestone → later (owner's MVP cut: gatekeeper hardening: security after the concept)
- 2026-12-27 later → backlog, rewritten: the owner approved one rank of nodes, and the gate is its third step; takes in TP-088
