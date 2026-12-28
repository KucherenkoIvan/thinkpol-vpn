---
id: TP-396
title: "Any node can be an entry and a relay, by p2p"
milestone: M5
area: agent, dataplane
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-395]
refs: [N8, docs/design/nodes.md#processes]
owner: "claude"
branch: "tp-396-ingress-by-p2p"
---

## Goal
A computer at home, Linux, macOS or Windows, lets other nodes of its space in and passes their traffic on, while its member goes on using it. A space with no rented server works well then: a node needs a `p2p` link to one that relays, not to each other node.

## Decisions
- The owner, 2026-12-27, [step 2 of the design](../../docs/design/nodes.md#steps).
- Ingress on such a node is by `p2p` alone, so no process of its own and no public port.
- Its machine's owner allows ingress and relay in `config.json`, as on any node.
- A node that lets others in keeps its ways open while nobody talks, as a server's `p2p` does today: others have to find it at any time. One that doesn't stays silent.
- What it passes on never reaches its own programs or its home network, and is counted in the status as others' traffic.
- While its member picks Disconnect, it serves nobody.

## Won't handle
- Egress on such a node: set aside until the owner asks (step 4).
- A laptop that sleeps: its neighbors use another way, or wait.

## Done when
In the lab, two nodes behind home routers of two providers reach each other through a third one at home that has LAN on, without any server, and with the kill switch on nothing else leaves any of them. The third one's member notices nothing but the traffic. Switched off in its `config.json`, it relays nothing and says so.

## Log
- 2026-12-27 created in backlog, the owner approved the design
- 2026-12-28 backlog → in-progress — owner: claude, branch: tp-396-ingress-by-p2p
